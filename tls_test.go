package main

import (
	"crypto/tls"
	"crypto/x509"
	"io"
	"net"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/quic-go/quic-go/http3"
)

func testCertificate(t *testing.T) tls.Certificate {
	t.Helper()
	dir := t.TempDir()
	certPath, keyPath, err := ensureSelfSigned(dir, "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	pair, err := tls.LoadX509KeyPair(certPath, keyPath)
	if err != nil {
		t.Fatal(err)
	}
	return pair
}

func TestEnsureSelfSigned(t *testing.T) {
	dir := t.TempDir()
	certPath, keyPath, err := ensureSelfSigned(dir, "example.local")
	if err != nil {
		t.Fatal(err)
	}
	pair, err := tls.LoadX509KeyPair(certPath, keyPath)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	for _, host := range []string{"localhost", "127.0.0.1", "::1", "example.local"} {
		if err := leaf.VerifyHostname(host); err != nil {
			t.Fatalf("证书未覆盖 %s: %v", host, err)
		}
	}
	if time.Until(leaf.NotAfter) < 24*time.Hour {
		t.Fatalf("证书有效期过短: %v", leaf.NotAfter)
	}
	before, _ := os.ReadFile(certPath)
	certPath2, _, err := ensureSelfSigned(dir, "example.local")
	if err != nil {
		t.Fatal(err)
	}
	after, _ := os.ReadFile(certPath2)
	if string(before) != string(after) {
		t.Fatal("重复调用应复用有效证书")
	}
}

// TestTLSVersionsAndHTTP2 验证仅允许 TLS 1.2/1.3，并自动协商 HTTP/2。
func TestTLSVersionsAndHTTP2(t *testing.T) {
	cert := testCertificate(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Alt-Svc", `h3=":443"; ma=86400`)
			_, _ = io.WriteString(w, "ok")
		}),
		TLSConfig: serverTLSConfig(cert),
	}
	go func() { _ = srv.ServeTLS(ln, "", "") }()
	defer srv.Close()
	addr := ln.Addr().String()

	// 等待服务就绪
	deadline := time.Now().Add(3 * time.Second)
	for {
		c, err := tls.Dial("tcp", addr, &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS13, MaxVersion: tls.VersionTLS13})
		if err == nil {
			_ = c.Close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("TLS 1.3 应在 3 秒内可用: %v", err)
		}
		time.Sleep(20 * time.Millisecond)
	}

	cases := []struct {
		version uint16
		allow   bool
	}{
		{tls.VersionTLS12, true},
		{tls.VersionTLS13, true},
		{tls.VersionTLS11, false},
		{tls.VersionTLS10, false},
	}
	for _, tc := range cases {
		c, err := tls.Dial("tcp", addr, &tls.Config{InsecureSkipVerify: true, MinVersion: tc.version, MaxVersion: tc.version})
		if tc.allow {
			if err != nil {
				t.Fatalf("TLS 0x%x 应允许: %v", tc.version, err)
			}
			if c.ConnectionState().Version != tc.version {
				t.Fatalf("协商版本不符: 期望 0x%x 实际 0x%x", tc.version, c.ConnectionState().Version)
			}
			_ = c.Close()
		} else if err == nil {
			_ = c.Close()
			t.Fatalf("TLS 0x%x 应被拒绝", tc.version)
		}
	}

	// HTTP/2 协商
	client := &http.Client{Transport: &http.Transport{
		TLSClientConfig:   &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS12},
		ForceAttemptHTTP2: true,
	}}
	resp, err := client.Get("https://" + addr + "/")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.ProtoMajor != 2 || string(body) != "ok" {
		t.Fatalf("期望 HTTP/2 响应，得到 %s %q", resp.Proto, body)
	}
	if resp.TLS == nil || resp.TLS.NegotiatedProtocol != "h2" {
		t.Fatalf("ALPN 未协商 h2: %+v", resp.TLS)
	}
	if resp.Header.Get("Alt-Svc") == "" {
		t.Fatal("缺少 Alt-Svc 头")
	}
}

// TestHTTP3 验证 QUIC / HTTP/3 服务端与客户端可用。
func TestHTTP3(t *testing.T) {
	cert := testCertificate(t)
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	h3srv := &http3.Server{
		Handler:   http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, "h3-ok") }),
		TLSConfig: &tls.Config{Certificates: []tls.Certificate{cert}},
	}
	go func() { _ = h3srv.Serve(pc) }()
	defer h3srv.Close()
	addr := pc.LocalAddr().String()

	tr := &http3.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS13}}
	defer tr.Close()
	client := &http.Client{Transport: tr}
	deadline := time.Now().Add(3 * time.Second)
	for {
		resp, err := client.Get("https://" + addr + "/")
		if err == nil {
			defer resp.Body.Close()
			body, _ := io.ReadAll(resp.Body)
			if resp.ProtoMajor != 3 || string(body) != "h3-ok" {
				t.Fatalf("期望 HTTP/3 响应，得到 %s %q", resp.Proto, body)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("HTTP/3 请求失败: %v", err)
		}
		time.Sleep(30 * time.Millisecond)
	}
}
