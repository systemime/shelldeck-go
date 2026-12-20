package e2e

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func handshake(t *testing.T) (*Session, *Client) {
	t.Helper()
	dir := t.TempDir()
	static, err := ServerKey(dir)
	if err != nil {
		t.Fatal(err)
	}
	client, err := NewClient(static.PublicKey().Bytes())
	if err != nil {
		t.Fatal(err)
	}
	sess, err := NewSession(static, client.Hello)
	if err != nil {
		t.Fatal(err)
	}
	if err := client.Finish(sess.Reply); err != nil {
		t.Fatal(err)
	}
	if len(client.Hello) != 32 || len(sess.Reply) != 32 {
		t.Fatalf("bad hello/reply length: %d/%d", len(client.Hello), len(sess.Reply))
	}
	return sess, client
}

func TestHandshakeMultiFrame(t *testing.T) {
	sess, client := handshake(t)
	for i, msg := range []string{"hello", "", "second", string(bytes.Repeat([]byte("x"), 4096))} {
		f, err := client.Seal([]byte(msg))
		if err != nil {
			t.Fatal(err)
		}
		got, err := sess.Open(f)
		if err != nil {
			t.Fatalf("frame %d: %v", i, err)
		}
		if string(got) != msg {
			t.Fatalf("frame %d: got %q want %q", i, got, msg)
		}
		back, err := sess.Seal([]byte(msg))
		if err != nil {
			t.Fatal(err)
		}
		got2, err := client.Open(back)
		if err != nil {
			t.Fatalf("reply %d: %v", i, err)
		}
		if string(got2) != msg {
			t.Fatalf("reply %d: got %q want %q", i, got2, msg)
		}
	}
}

func TestTamperAndOrder(t *testing.T) {
	sess, client := handshake(t)
	f0, _ := client.Seal([]byte("first"))
	f1, _ := client.Seal([]byte("second"))

	// 乱序
	if _, err := sess.Open(f1); err == nil {
		t.Fatal("reordered frame should fail")
	}
	// 乱序失败不递增计数器，f0 仍可解
	if got, err := sess.Open(f0); err != nil || string(got) != "first" {
		t.Fatalf("f0 after failed open: %q, %v", got, err)
	}
	// 篡改
	bad := append([]byte{}, f1...)
	bad[0] ^= 1
	if _, err := sess.Open(bad); err == nil {
		t.Fatal("tampered frame should fail")
	}
	// 截断
	if _, err := sess.Open(f1[:len(f1)-1]); err == nil {
		t.Fatal("truncated frame should fail")
	}
	if got, err := sess.Open(f1); err != nil || string(got) != "second" {
		t.Fatalf("f1 after failed opens: %q, %v", got, err)
	}

	// 回放
	if _, err := sess.Open(f0); err == nil {
		t.Fatal("replayed frame should fail")
	}

	// 反方向篡改同样失败
	s0, _ := sess.Seal([]byte("reply"))
	s0[5] ^= 0x80
	if _, err := client.Open(s0); err == nil {
		t.Fatal("tampered reply should fail")
	}
}

func TestServerKeyPersistenceAndPublic(t *testing.T) {
	dir := t.TempDir()
	k1, err := ServerKey(dir)
	if err != nil {
		t.Fatal(err)
	}
	p1, err := Public(dir)
	if err != nil {
		t.Fatal(err)
	}
	k2, err := ServerKey(dir)
	if err != nil {
		t.Fatal(err)
	}
	p2, err := Public(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(k1.Bytes(), k2.Bytes()) || p1 != p2 {
		t.Fatal("key/pub not stable across calls")
	}
	if len(p1) != 43 || bytes.ContainsAny([]byte(p1), "=+/") {
		t.Fatalf("public not base64url unpadded: %q", p1)
	}
	raw, err := os.ReadFile(filepath.Join(dir, KeyFile))
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) == 0 || bytes.ContainsAny(raw, "\n") {
		t.Fatalf("unexpected key file content: %q", raw)
	}

	// 不同目录生成不同密钥
	other, err := ServerKey(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(k1.Bytes(), other.Bytes()) {
		t.Fatal("distinct config dirs got same key")
	}

	// 损坏文件重新生成并覆盖
	if err := os.WriteFile(filepath.Join(dir, KeyFile), []byte("not base64!!"), 0o600); err != nil {
		t.Fatal(err)
	}
	k3, err := ServerKey(dir)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(k1.Bytes(), k3.Bytes()) {
		t.Fatal("corrupt key should regenerate")
	}
	// 重新生成后持久化稳定
	k4, err := ServerKey(dir)
	if err != nil || !bytes.Equal(k3.Bytes(), k4.Bytes()) {
		t.Fatalf("regenerated key not persisted: %v", err)
	}

	// 长度不对的 base64（合法编码但非 32 字节）也视为损坏
	if err := os.WriteFile(filepath.Join(dir, KeyFile), []byte("AAAA"), 0o600); err != nil {
		t.Fatal(err)
	}
	k5, err := ServerKey(dir)
	if err != nil || bytes.Equal(k3.Bytes(), k5.Bytes()) {
		t.Fatalf("short key should regenerate: %v", err)
	}
}

func TestKeyDirectionAndAgreement(t *testing.T) {
	// 双方密钥一致：手动按协议推导并与 API 对比
	sess, client := handshake(t)
	msg := []byte("direction check")
	f, _ := client.Seal(msg)
	// 服务端用 Session.in 解出；证明 client.out == server.in
	if got, err := sess.Open(f); err != nil || !bytes.Equal(got, msg) {
		t.Fatalf("client->server mismatch: %q %v", got, err)
	}
	// 反方向用 client.in 解 server.out
	back, _ := sess.Seal(msg)
	if got, err := client.Open(back); err != nil || !bytes.Equal(got, msg) {
		t.Fatalf("server->client mismatch: %q %v", got, err)
	}
	// 用错误方向应失败
	if _, err := sess.Open(back); err == nil {
		t.Fatal("server out must not decrypt as server in")
	}
	if _, err := client.Open(f); err == nil {
		t.Fatal("client out must not decrypt as client in")
	}
}

func TestBadInputs(t *testing.T) {
	dir := t.TempDir()
	k, _ := ServerKey(dir)
	if _, err := NewSession(k, nil); err == nil {
		t.Fatal("nil client eph should fail")
	}
	if _, err := NewSession(k, make([]byte, 31)); err == nil {
		t.Fatal("short client eph should fail")
	}
	if _, err := NewClient(make([]byte, 31)); err == nil {
		t.Fatal("short server pub should fail")
	}
	c, err := NewClient(k.PublicKey().Bytes())
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Finish(make([]byte, 31)); err == nil {
		t.Fatal("short reply should fail")
	}
	if _, err := c.Seal([]byte("x")); err == nil {
		t.Fatal("seal before Finish should fail")
	}
}
