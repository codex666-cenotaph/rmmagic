package cloud

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
)

// fakeSTS answers AssumeRole like AWS STS and records the requests.
type fakeSTS struct {
	*httptest.Server
	mu   sync.Mutex
	reqs []url.Values
	deny bool
}

func newFakeSTS(t *testing.T) *fakeSTS {
	f := &fakeSTS{}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		f.mu.Lock()
		f.reqs = append(f.reqs, r.PostForm)
		deny := f.deny
		f.mu.Unlock()
		if deny || !strings.Contains(r.Header.Get("Authorization"), "Credential=AKIDLONGLIVED/") {
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `<ErrorResponse><Error><Type>Sender</Type><Code>AccessDenied</Code><Message>not allowed to assume the role</Message></Error></ErrorResponse>`)
			return
		}
		exp := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
		fmt.Fprintf(w, `<AssumeRoleResponse xmlns="https://sts.amazonaws.com/doc/2011-06-15/"><AssumeRoleResult>`+
			`<Credentials><AccessKeyId>ASIATEMP%d</AccessKeyId><SecretAccessKey>tempsecret</SecretAccessKey>`+
			`<SessionToken>session-token</SessionToken><Expiration>%s</Expiration></Credentials>`+
			`</AssumeRoleResult></AssumeRoleResponse>`, len(f.reqs), exp)
	}))
	t.Cleanup(f.Close)
	return f
}

func (f *fakeSTS) last() url.Values {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reqs[len(f.reqs)-1]
}

var longLived = DestSecrets{RepoPassword: "pw", S3AccessKey: "AKIDLONGLIVED", S3SecretKey: "long-lived-secret"}

func TestSTSURLAndValidation(t *testing.T) {
	for _, c := range []struct {
		cfg  DestConfig
		want string
	}{
		{DestConfig{Endpoint: "https://s3.eu-central-1.amazonaws.com", Region: "eu-central-1"}, "https://sts.eu-central-1.amazonaws.com"},
		{DestConfig{Endpoint: "https://s3.amazonaws.com"}, "https://sts.amazonaws.com"},
		{DestConfig{Endpoint: "https://s3.nas.example.test:9000"}, "https://s3.nas.example.test:9000"},
		{DestConfig{Endpoint: "https://s3.nas.example.test", STSEndpoint: "https://sts.nas.example.test"}, "https://sts.nas.example.test"},
	} {
		if got := c.cfg.STSURL(); got != c.want {
			t.Errorf("STSURL(%+v) = %s, want %s", c.cfg, got, c.want)
		}
	}
	base := func() DestConfig {
		return DestConfig{Endpoint: "https://s3.nas.example.test", Bucket: "backups", Credentials: CredsSTS}
	}
	c := base()
	if msg := ValidateDest(DestS3, &c); msg != "" || c.SessionHours != 1 || c.Credentials != CredsSTS {
		t.Fatalf("sts defaults: %q %+v", msg, c)
	}
	for name, mod := range map[string]func(*DestConfig){
		"13 hours":       func(c *DestConfig) { c.SessionHours = 13 },
		"bad mode":       func(c *DestConfig) { c.Credentials = "oidc" },
		"bad role":       func(c *DestConfig) { c.RoleARN = "role/x" },
		"bad endpoint":   func(c *DestConfig) { c.STSEndpoint = "ftp://x" },
		"aws needs role": func(c *DestConfig) { c.Endpoint = "https://s3.amazonaws.com" },
	} {
		c := base()
		mod(&c)
		if msg := ValidateDest(DestS3, &c); msg == "" {
			t.Errorf("%s accepted", name)
		}
	}
	c = DestConfig{Endpoint: "https://s3.nas.example.test", Bucket: "backups", SessionHours: 5, RoleARN: "arn:aws:iam::1:role/x"}
	if msg := ValidateDest(DestS3, &c); msg != "" || c.SessionHours != 0 || c.RoleARN != "" {
		t.Fatalf("static mode keeps sts fields: %q %+v", msg, c)
	}
}

func TestDestParamsSTS(t *testing.T) {
	cfg, _ := json.Marshal(DestConfig{Endpoint: "https://s3.nas.example.test", Bucket: "b", Credentials: CredsSTS, SessionHours: 2})
	d := destForTest(cfg)
	p, err := DestParams(d, longLived, "acme-12345678")
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range p {
		if strings.HasPrefix(k, "SECRET_AWS") || strings.Contains(v, "long-lived") || strings.Contains(v, "AKIDLONGLIVED") {
			t.Fatalf("long-lived key in an sts task: %s=%s", k, v)
		}
	}
	if p[STSParam] != "1" || p["BACKUP_REPO_NAME"] != "acme-12345678" || p["BACKUP_REPO"] != "s3:https://s3.nas.example.test/b/acme-12345678" {
		t.Fatalf("params: %v", p)
	}
	// Static mode: unchanged, and InjectSendSecrets leaves it alone.
	cfg, _ = json.Marshal(DestConfig{Endpoint: "https://s3.nas.example.test", Bucket: "b"})
	p, _ = DestParams(destForTest(cfg), longLived, "acme-12345678")
	if p["SECRET_AWS_ACCESS_KEY_ID"] != "AKIDLONGLIVED" || p[STSParam] != "" {
		t.Fatalf("static params: %v", p)
	}
	out, err := InjectSendSecrets(t.Context(), nil, nil, uuid.Nil, p, 3600)
	if err != nil || out["SECRET_AWS_SESSION_TOKEN"] != "" {
		t.Fatalf("static params touched: %v %v", out, err)
	}
}

func TestMintS3Session(t *testing.T) {
	f := newFakeSTS(t)
	c := DestConfig{Endpoint: "https://s3.nas.example.test", STSEndpoint: f.URL, Bucket: "backups", Prefix: "rmm",
		Region: "eu-west-1", Credentials: CredsSTS, RoleARN: "arn:aws:iam::123456789012:role/rmmagic-backup", SessionHours: 3}
	s, err := MintS3Session(c, longLived, "acme-12345678", 3*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if s.AccessKey != "ASIATEMP1" || s.SecretKey != "tempsecret" || s.SessionToken != "session-token" || s.Expires.IsZero() {
		t.Fatalf("session: %+v", s)
	}
	q := f.last()
	if q.Get("Action") != "AssumeRole" || q.Get("DurationSeconds") != "10800" ||
		q.Get("RoleArn") != c.RoleARN || q.Get("RoleSessionName") != "rmmagic-acme-12345678" {
		t.Fatalf("request: %v", q)
	}
	// The session can only reach this repository.
	pol := q.Get("Policy")
	for _, want := range []string{`"arn:aws:s3:::backups/rmm/acme-12345678/*"`, `"rmm/acme-12345678/*"`, `"s3:prefix"`} {
		if !strings.Contains(pol, want) {
			t.Fatalf("policy lacks %s: %s", want, pol)
		}
	}
	if strings.Contains(pol, `"arn:aws:s3:::backups/*"`) || strings.Contains(pol, `"s3:*"`) {
		t.Fatalf("policy too wide: %s", pol)
	}
	// Refused: an error naming the endpoint.
	f.deny = true
	if _, err := MintS3Session(c, longLived, "acme-12345678", time.Hour); err == nil ||
		!strings.Contains(err.Error(), f.URL) || !strings.Contains(err.Error(), "not allowed to assume the role") {
		t.Fatalf("denied: %v", err)
	}
	if _, err := MintS3Session(c, DestSecrets{}, "x", time.Hour); err == nil {
		t.Fatal("minted without a key")
	}
}

func destForTest(cfg []byte) store.BackupDestination {
	return store.BackupDestination{ID: uuid.New(), Name: "nas", Kind: DestS3, Config: cfg}
}
