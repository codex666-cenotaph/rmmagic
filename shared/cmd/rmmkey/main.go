// Command rmmkey manages rmmagic's hybrid (Ed25519 + ML-DSA-65) signing
// keys for agent releases (shared/hybridsig). It needs nothing but the Go
// standard library and this module, so CI and deploy hosts can run it
// with `go run ./cmd/rmmkey` from shared/ (or in a golang container).
//
//	rmmkey generate [-pem]          new private key on stdout (base64, or PEM with -pem)
//	rmmkey public                   public key (base64, as agents embed it) of the private key on stdin
//	rmmkey fingerprint              fingerprint of the private or public key on stdin
//	rmmkey sign -in FILE -out SIG   sign FILE (agent update domain) with the private key on stdin
//	rmmkey verify -in FILE -sig SIG -pub BASE64
//
// The private key is read from stdin, or from the environment variable
// named by -key-env (default RMM_UPDATE_SIGNING_KEY) when stdin is a
// terminal or empty, never from a command-line argument (it would show
// up in process listings and shell history).
package main

import (
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/codex666-cenotaph/rmmagic/shared/hybridsig"
)

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	var err error
	switch os.Args[1] {
	case "generate":
		err = generate(os.Args[2:])
	case "public":
		err = public(os.Args[2:])
	case "fingerprint":
		err = fingerprint(os.Args[2:])
	case "sign":
		err = sign(os.Args[2:])
	case "verify":
		err = verify(os.Args[2:])
	default:
		usage()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "rmmkey:", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, `usage:
  rmmkey generate [-pem]
  rmmkey public        < private-key
  rmmkey fingerprint   < private-or-public-key
  rmmkey sign -in FILE -out FILE.sig   < private-key
  rmmkey verify -in FILE -sig FILE.sig -pub BASE64-PUBLIC-KEY`)
	os.Exit(2)
}

func readKeyText(env string) (string, error) {
	if fi, err := os.Stdin.Stat(); err == nil && fi.Mode()&os.ModeCharDevice == 0 {
		b, err := io.ReadAll(io.LimitReader(os.Stdin, 64<<10))
		if err != nil {
			return "", err
		}
		if s := strings.TrimSpace(string(b)); s != "" {
			return s, nil
		}
	}
	if s := strings.TrimSpace(os.Getenv(env)); s != "" {
		return s, nil
	}
	return "", fmt.Errorf("no key on stdin and %s is not set", env)
}

func privateKey(env string) (*hybridsig.PrivateKey, error) {
	s, err := readKeyText(env)
	if err != nil {
		return nil, err
	}
	return hybridsig.ParsePrivateKeyText(s)
}

func generate(args []string) error {
	fs := flag.NewFlagSet("generate", flag.ExitOnError)
	asPEM := fs.Bool("pem", false, "print a PEM block instead of base64")
	_ = fs.Parse(args)
	k, err := hybridsig.GenerateKey()
	if err != nil {
		return err
	}
	if *asPEM {
		_, err = os.Stdout.Write(hybridsig.MarshalPrivateKeyPEM(k))
		return err
	}
	_, err = fmt.Println(base64.StdEncoding.EncodeToString(k.Bytes()))
	return err
}

func public(args []string) error {
	fs := flag.NewFlagSet("public", flag.ExitOnError)
	env := fs.String("key-env", "RMM_UPDATE_SIGNING_KEY", "environment variable holding the private key")
	_ = fs.Parse(args)
	k, err := privateKey(*env)
	if err != nil {
		return err
	}
	_, err = fmt.Println(hybridsig.EncodePublicKeyText(k.Public()))
	return err
}

func fingerprint(args []string) error {
	fs := flag.NewFlagSet("fingerprint", flag.ExitOnError)
	env := fs.String("key-env", "RMM_UPDATE_SIGNING_KEY", "environment variable holding the key")
	_ = fs.Parse(args)
	s, err := readKeyText(*env)
	if err != nil {
		return err
	}
	if pub, err := hybridsig.ParsePublicKeyText(s); err == nil {
		_, err = fmt.Println(pub.FingerprintString())
		return err
	}
	k, err := hybridsig.ParsePrivateKeyText(s)
	if err != nil {
		return err
	}
	_, err = fmt.Println(k.Public().FingerprintString())
	return err
}

func sign(args []string) error {
	fs := flag.NewFlagSet("sign", flag.ExitOnError)
	in := fs.String("in", "", "file to sign")
	out := fs.String("out", "", "signature output file (raw bytes)")
	env := fs.String("key-env", "RMM_UPDATE_SIGNING_KEY", "environment variable holding the private key")
	_ = fs.Parse(args)
	if *in == "" || *out == "" {
		return errors.New("-in and -out are required")
	}
	k, err := privateKey(*env)
	if err != nil {
		return err
	}
	data, err := os.ReadFile(*in)
	if err != nil {
		return err
	}
	sig, err := k.Sign(hybridsig.DomainAgentUpdate, data)
	if err != nil {
		return err
	}
	return os.WriteFile(*out, sig, 0o644)
}

func verify(args []string) error {
	fs := flag.NewFlagSet("verify", flag.ExitOnError)
	in := fs.String("in", "", "signed file")
	sigFile := fs.String("sig", "", "signature file (raw bytes)")
	pubText := fs.String("pub", "", "public key (base64)")
	_ = fs.Parse(args)
	pub, err := hybridsig.ParsePublicKeyText(*pubText)
	if err != nil {
		return err
	}
	data, err := os.ReadFile(*in)
	if err != nil {
		return err
	}
	sig, err := os.ReadFile(*sigFile)
	if err != nil {
		return err
	}
	if err := hybridsig.Verify(pub, hybridsig.DomainAgentUpdate, data, sig); err != nil {
		return err
	}
	fmt.Println("OK", pub.FingerprintString())
	return nil
}
