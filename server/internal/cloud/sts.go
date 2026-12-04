package cloud

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/minio/minio-go/v7/pkg/signer"

	"github.com/codex666-cenotaph/rmmagic/server/internal/secrets"
	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
)

// Temporary S3 credentials. With an "sts" destination the long-lived
// access key never leaves the RMM server: when a task is sent to a
// server's agent, the RMM server asks the destination's STS endpoint
// (AWS-compatible AssumeRole) for a session key that expires after the
// destination's session_hours (or the task's timeout, if shorter) and,
// through a session policy, only works on that task's repository.

// Destination credential modes (DestConfig.Credentials).
const (
	CredsStatic = "static"
	CredsSTS    = "sts"
)

// STSParam marks a task whose S3 keys are minted when it is sent.
const STSParam = "BACKUP_S3_STS"

// stsClient talks to STS endpoints; replaced in tests.
var stsClient = &http.Client{Timeout: 10 * time.Second}

func isAWS(endpoint string) bool {
	u, err := url.Parse(endpoint)
	return err == nil && (u.Hostname() == "amazonaws.com" || strings.HasSuffix(u.Hostname(), ".amazonaws.com"))
}

// STSURL is the STS endpoint keys are requested from: the configured one,
// AWS's regional STS for an AWS endpoint, else the S3 endpoint itself
// (MinIO and most self-hosted S3 servers answer STS there).
func (c DestConfig) STSURL() string {
	if c.STSEndpoint != "" {
		return c.STSEndpoint
	}
	if isAWS(c.Endpoint) {
		if c.Region == "" || c.Region == "us-east-1" {
			return "https://sts.amazonaws.com"
		}
		return "https://sts." + c.Region + ".amazonaws.com"
	}
	return c.Endpoint
}

// repoPolicy allows the session only into one repository: its objects,
// listing below it and the bucket's location. restic treats a refused
// bucket check as "the bucket exists".
func repoPolicy(c DestConfig, repoName string) string {
	key := repoName
	if c.Prefix != "" {
		key = c.Prefix + "/" + repoName
	}
	bucket := "arn:aws:s3:::" + c.Bucket
	type stmt struct {
		Effect    string         `json:"Effect"`
		Action    []string       `json:"Action"`
		Resource  []string       `json:"Resource"`
		Condition map[string]any `json:"Condition,omitempty"`
	}
	pol := map[string]any{
		"Version": "2012-10-17",
		"Statement": []stmt{
			{Effect: "Allow", Action: []string{"s3:GetBucketLocation"}, Resource: []string{bucket}},
			{Effect: "Allow", Action: []string{"s3:ListBucket"}, Resource: []string{bucket},
				Condition: map[string]any{"StringLike": map[string]any{"s3:prefix": []string{key, key + "/*"}}}},
			{Effect: "Allow", Action: []string{"s3:GetObject", "s3:PutObject", "s3:DeleteObject"},
				Resource: []string{bucket + "/" + key + "/*"}},
		},
	}
	b, _ := json.Marshal(pol)
	return string(b)
}

// S3Session is a minted temporary key.
type S3Session struct {
	AccessKey, SecretKey, SessionToken string
	Expires                            time.Time
}

// MintS3Session asks the destination's STS for a key valid for d, limited
// to repoName: an AWS-style AssumeRole call, signed with the long-lived key.
func MintS3Session(c DestConfig, sec DestSecrets, repoName string, d time.Duration) (S3Session, error) {
	if sec.S3AccessKey == "" || sec.S3SecretKey == "" {
		return S3Session{}, errors.New("the destination has no access key to request temporary keys with")
	}
	secs := int(d / time.Second)
	if secs < 900 { // the AssumeRole minimum
		secs = 900
	}
	if max := 12 * 3600; secs > max {
		secs = max
	}
	region := c.Region
	if region == "" {
		region = "us-east-1"
	}
	endpoint := c.STSURL()
	fail := func(format string, a ...any) (S3Session, error) {
		return S3Session{}, fmt.Errorf("could not get temporary S3 keys from %s: %s", endpoint, fmt.Sprintf(format, a...))
	}
	v := url.Values{}
	v.Set("Action", "AssumeRole")
	v.Set("Version", "2011-06-15")
	v.Set("DurationSeconds", strconv.Itoa(secs))
	v.Set("RoleSessionName", sessionName(repoName))
	v.Set("Policy", repoPolicy(c, repoName))
	if c.RoleARN != "" {
		v.Set("RoleArn", c.RoleARN)
	}
	body := v.Encode()
	u, err := url.Parse(endpoint)
	if err != nil {
		return fail("%v", err)
	}
	u.Path = "/"
	req, err := http.NewRequest(http.MethodPost, u.String(), strings.NewReader(body))
	if err != nil {
		return fail("%v", err)
	}
	sum := sha256.Sum256([]byte(body))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("X-Amz-Content-Sha256", hex.EncodeToString(sum[:]))
	req = signer.SignV4STS(*req, sec.S3AccessKey, sec.S3SecretKey, region)
	resp, err := stsClient.Do(req)
	if err != nil {
		return fail("%v", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	// Element names without namespaces: AWS, MinIO and other STS servers
	// answer alike, with or without xmlns.
	var ok struct {
		Result struct {
			Credentials struct {
				AccessKeyID     string    `xml:"AccessKeyId"`
				SecretAccessKey string    `xml:"SecretAccessKey"`
				SessionToken    string    `xml:"SessionToken"`
				Expiration      time.Time `xml:"Expiration"`
			} `xml:"Credentials"`
		} `xml:"AssumeRoleResult"`
	}
	if resp.StatusCode != http.StatusOK {
		var e struct {
			Code    string `xml:"Error>Code"`
			Message string `xml:"Error>Message"`
			Code2   string `xml:"Code"`
			Msg2    string `xml:"Message"`
		}
		_ = xml.Unmarshal(raw, &e)
		code, msg := e.Code+e.Code2, e.Message+e.Msg2
		if code == "" && msg == "" {
			msg = strings.TrimSpace(string(raw))
			if len(msg) > 200 {
				msg = msg[:200] + "…"
			}
		}
		return fail("HTTP %d %s %s", resp.StatusCode, code, msg)
	}
	if err := xml.Unmarshal(raw, &ok); err != nil {
		return fail("unreadable answer: %v", err)
	}
	cr := ok.Result.Credentials
	if cr.AccessKeyID == "" || cr.SecretAccessKey == "" || cr.SessionToken == "" {
		return fail("the answer holds no temporary key")
	}
	return S3Session{AccessKey: cr.AccessKeyID, SecretKey: cr.SecretAccessKey, SessionToken: cr.SessionToken,
		Expires: cr.Expiration}, nil
}

// sessionName shows in the provider's logs which repository a key was for.
func sessionName(repo string) string {
	n := "rmmagic-" + repo
	b := []rune{}
	for _, r := range n {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("=,.@-_", r) {
			b = append(b, r)
		}
	}
	if len(b) > 64 {
		b = b[:64]
	}
	return string(b)
}

// TestSTS checks, when a destination is saved, that temporary keys can be
// had (for the reachability check's repository).
func TestSTS(c DestConfig, sec DestSecrets) error {
	_, err := MintS3Session(c, sec, CheckRepoName, 15*time.Minute)
	return err
}

// InjectSendSecrets adds the temporary S3 keys to a task's parameters as
// it is sent to the agent. Parameters without STSParam come back as they
// are. The keys are only in the frame sent, never in the database.
func InjectSendSecrets(ctx context.Context, tx pgx.Tx, box *secrets.Box, tenantID uuid.UUID,
	params map[string]string, timeoutS int) (map[string]string, error) {
	if params[STSParam] != "1" {
		return params, nil
	}
	destID, err := uuid.Parse(params["BACKUP_DEST_ID"])
	if err != nil {
		return nil, errors.New("task has no backup destination")
	}
	d, err := store.GetBackupDestination(ctx, tx, destID)
	if err != nil {
		return nil, fmt.Errorf("backup destination: %w", err)
	}
	var c DestConfig
	if err := json.Unmarshal(d.Config, &c); err != nil {
		return nil, err
	}
	sec, err := OpenDestSecrets(box, tenantID, d.ID, d.SecretsSealed)
	if err != nil {
		return nil, fmt.Errorf("backup destination secrets: %w", err)
	}
	repo := params["BACKUP_REPO_NAME"]
	if repo == "" || strings.ContainsAny(repo, "/*?") {
		return nil, errors.New("task has no repository name")
	}
	hours := c.SessionHours
	if hours < 1 {
		hours = 1
	}
	valid := time.Duration(hours) * time.Hour
	// Never longer than the task can run (plus a margin for it to start).
	if t := time.Duration(timeoutS)*time.Second + 10*time.Minute; timeoutS > 0 && t < valid {
		valid = t
	}
	s, err := MintS3Session(c, sec, repo, valid)
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(params)+4)
	for k, v := range params {
		out[k] = v
	}
	out["SECRET_AWS_ACCESS_KEY_ID"] = s.AccessKey
	out["SECRET_AWS_SECRET_ACCESS_KEY"] = s.SecretKey
	out["SECRET_AWS_SESSION_TOKEN"] = s.SessionToken
	if !s.Expires.IsZero() {
		out["BACKUP_S3_KEY_EXPIRES"] = strconv.FormatInt(s.Expires.Unix(), 10)
	}
	return out, nil
}
