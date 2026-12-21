// Throwaway M0 probe: TOS RSA login + cookie dump + endpoint checks.
// NOT part of the product; kept untracked for VM verification runs.
//
//	go run ./cmd/m0probe -base http://IP:8181 -user u -pass p [-out f] [-probe] [-create name=pass]
package main

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strings"
	"time"
)

type probe struct {
	base    string
	cookies map[string]string
	http    *http.Client
}

func (p *probe) header() http.Header {
	h := http.Header{}
	h.Set("X-Requested-With", "XMLHttpRequest")
	if tok := p.cookies["X-Csrf-Token"]; tok != "" {
		h.Set("X-Csrf-Token", tok)
	}
	var pairs []string
	for k, v := range p.cookies {
		pairs = append(pairs, k+"="+v)
	}
	sort.Strings(pairs)
	if len(pairs) > 0 {
		h.Set("Cookie", strings.Join(pairs, "; "))
	}
	return h
}

func (p *probe) store(resp *http.Response) {
	for _, ck := range resp.Cookies() {
		if ck.Value != "" {
			p.cookies[ck.Name] = ck.Value
		}
	}
}

func (p *probe) do(method, path string, body []byte) (int, string, http.Header) {
	var rdr io.Reader
	if body != nil {
		rdr = bytes.NewReader(body)
	}
	req, _ := http.NewRequest(method, p.base+path, rdr)
	req.Header = p.header()
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := p.http.Do(req)
	if err != nil {
		return 0, "ERR: " + err.Error(), nil
	}
	defer resp.Body.Close()
	p.store(resp)
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	return resp.StatusCode, string(raw), resp.Header
}

func (p *probe) rsaToken() (string, error) {
	req, _ := http.NewRequest("POST", p.base+"/v2/login", bytes.NewReader([]byte("{}")))
	req.Header = p.header()
	req.Header.Set("Content-Type", "application/json")
	resp, err := p.http.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, resp.Body)
	return resp.Header.Get("X-Rsa-Token"), nil
}

func (p *probe) encrypt(pubPEM, plain string) (string, error) {
	pemBytes, _ := base64.StdEncoding.DecodeString(pubPEM)
	block, _ := pem.Decode(pemBytes)
	if block == nil {
		return "", fmt.Errorf("not PEM")
	}
	key, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		return "", err
	}
	rsaKey, _ := key.(*rsa.PublicKey)
	if rsaKey == nil {
		return "", fmt.Errorf("not RSA")
	}
	enc, err := rsa.EncryptPKCS1v15(rand.Reader, rsaKey, []byte(plain))
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(enc), nil
}

func (p *probe) login(user, pass string) error {
	// CSRF two-step: /v2/welcome 403s and issues X-Csrf-Token
	for i := 0; i < 3; i++ {
		st, _, _ := p.do("GET", "/v2/welcome", nil)
		if st == 200 {
			break
		}
	}
	tok, err := p.rsaToken()
	if err != nil || tok == "" {
		return fmt.Errorf("rsa token: %v", err)
	}
	enc, err := p.encrypt(tok, pass)
	if err != nil {
		return err
	}
	body, _ := json.Marshal(map[string]string{"username": user, "password": enc})
	st, raw, _ := p.do("POST", "/v2/login", body)
	fmt.Printf("login status=%d body=%.80s\n", st, strings.TrimSpace(raw))
	if st != 200 || strings.Contains(raw, "\"code\":false") {
		return fmt.Errorf("login failed")
	}
	return nil
}

func main() {
	base := flag.String("base", "http://169.254.104.128:8181", "TOS base")
	user := flag.String("user", "", "username")
	pass := flag.String("pass", "", "password")
	out := flag.String("out", "", "write session cookie to file")
	create := flag.String("create", "", `create user "name=password" (admin session required)`)
	flag.Parse()
	if *pass == "" || *user == "" {
		fmt.Println("need -user and -pass")
		os.Exit(2)
	}
	p := &probe{base: strings.TrimRight(*base, "/"), cookies: map[string]string{},
		http: &http.Client{Timeout: 30 * time.Second}}
	if err := p.login(*user, *pass); err != nil {
		fmt.Println("LOGIN FAIL:", err)
		os.Exit(1)
	}
	if *create != "" {
		kv := strings.SplitN(*create, "=", 2)
		tok, err := p.rsaToken()
		if err != nil || tok == "" {
			fmt.Println("no rsa token:", err)
			os.Exit(1)
		}
		enc, err := p.encrypt(tok, kv[1])
		if err != nil {
			fmt.Println("encrypt:", err)
			os.Exit(1)
		}
		body, _ := json.Marshal(map[string]any{
			"username": kv[0], "password": enc, "description": "pagent test",
			"groups": []any{}, "acls": []any{}, "quota_list": []any{},
			"no_modify_pwd": false, "email": "", "phone": "",
		})
		st, raw, _ := p.do("POST", "/v2/person/create/user", body)
		fmt.Printf("POST /v2/person/create/user -> %d %.200s\n", st, strings.TrimSpace(raw))
		return
	}
	var pairs []string
	for k, v := range p.cookies {
		pairs = append(pairs, k+"="+v)
	}
	sort.Strings(pairs)
	if *out != "" {
		if err := os.WriteFile(*out, []byte(strings.Join(pairs, "; ")), 0o600); err != nil {
			fmt.Println("write cookie:", err)
			os.Exit(1)
		}
	}
}
