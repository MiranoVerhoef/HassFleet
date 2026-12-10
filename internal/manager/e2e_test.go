package manager

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MiranoVerhoef/HassFleet/internal/connector"
	"github.com/MiranoVerhoef/HassFleet/internal/enroll"
	"github.com/MiranoVerhoef/HassFleet/internal/ha"
	"github.com/MiranoVerhoef/HassFleet/internal/hatest"
	"github.com/MiranoVerhoef/HassFleet/internal/proto"
)

func newTestManager(t *testing.T) *Manager {
	t.Helper()
	m, err := New(Config{DataDir: t.TempDir(), Version: "test"})
	if err != nil {
		t.Fatal(err)
	}
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{m.cert}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go m.serveControlOn(ln)
	_ = m.store.Update(func(d *Data) error { d.PublicAddress = ln.Addr().String(); return nil })
	return m
}

func addInstance(t *testing.T, m *Manager, name string) (string, string) {
	t.Helper()
	in := &Instance{ID: randomToken(9), Name: name, Mode: "app", Created: time.Now()}
	var key string
	err := m.store.Update(func(d *Data) error {
		var err error
		key, err = m.newCode(d, in)
		d.Instances = append(d.Instances, in)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return in.ID, key
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func (m *Manager) testView(id string) instanceView {
	in, days, _ := m.findInstance(id)
	return m.view(in, days)
}

func TestConnectorEndToEnd(t *testing.T) {
	m := newTestManager(t)
	fake := hatest.New(t)
	id, keyText := addInstance(t, m, "Thuis")
	key, err := enroll.Decode(keyText)
	if err != nil {
		t.Fatal(err)
	}
	statePath := filepath.Join(t.TempDir(), "state.json")
	ctx, cancel := context.WithCancel(context.Background())
	c := &connector.Connector{Key: key, Client: ha.New(fake.URL, hatest.Token), Mode: "app", StatePath: statePath, Version: "test"}
	done := make(chan error, 1)
	go func() { done <- c.Run(ctx) }()

	waitFor(t, "online with status", func() bool {
		v := m.testView(id)
		return v.Online && v.Status != nil
	})
	v := m.testView(id)
	if !v.Enrolled || len(v.Status.Updates) != 3 || len(v.Status.Issues) != 1 {
		t.Fatalf("unexpected view: %+v", v)
	}

	// The connector refuses anything outside its allowlist.
	if _, err := m.call(id, proto.Request{Op: "call_service"}, 5*time.Second); err == nil || !strings.Contains(err.Error(), "not allowed") {
		t.Fatalf("expected refusal, got %v", err)
	}

	if err := m.install(id, []string{"update.home_assistant_core_update"}, true); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "install call", func() bool { return len(fake.Installed()) == 1 })
	if got := fake.Installed()[0]; got["entity_id"] != "update.home_assistant_core_update" || got["backup"] != true {
		t.Fatalf("install body = %v", got)
	}

	// Reconnect: the stored token is used, not the (now spent) code.
	cancel()
	<-done
	waitFor(t, "offline", func() bool { return !m.testView(id).Online })
	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	go func() { _ = c.Run(ctx2) }()
	waitFor(t, "online again", func() bool { return m.testView(id).Online })

	// A second connector with the same key but no stored token is refused.
	other := &connector.Connector{Key: key, Client: ha.New(fake.URL, hatest.Token), Mode: "app", StatePath: filepath.Join(t.TempDir(), "s.json"), Version: "test"}
	ctx3, cancel3 := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel3()
	if err := other.RunOnce(ctx3); !errors.Is(err, connector.ErrKeyRejected) {
		t.Fatalf("reused key: got %v, want ErrKeyRejected", err)
	}
}

func TestWrongFingerprintRefused(t *testing.T) {
	m := newTestManager(t)
	fake := hatest.New(t)
	_, keyText := addInstance(t, m, "Thuis")
	key, _ := enroll.Decode(keyText)
	key.Fingerprint = strings.Repeat("0", 64)
	c := &connector.Connector{Key: key, Client: ha.New(fake.URL, hatest.Token), Mode: "app", StatePath: filepath.Join(t.TempDir(), "s.json")}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := c.RunOnce(ctx); err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Fatalf("expected certificate mismatch, got %v", err)
	}
}

func TestAPISetupAndAuth(t *testing.T) {
	m := newTestManager(t)
	srv := httptest.NewServer(m.Handler())
	defer srv.Close()

	do := func(method, path, body, cookie string, header bool) (*http.Response, map[string]any) {
		req, _ := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if header {
			req.Header.Set("X-HassFleet", "1")
		}
		if cookie != "" {
			req.Header.Set("Cookie", cookie)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return resp, out
	}

	if r, _ := do("POST", "/api/setup/admin", `{"username":"admin","password":"long-enough-pw"}`, "", false); r.StatusCode != 403 {
		t.Fatalf("missing header: %d", r.StatusCode)
	}
	if r, _ := do("POST", "/api/setup/admin", `{"username":"admin","password":"short"}`, "", true); r.StatusCode != 400 {
		t.Fatalf("short password: %d", r.StatusCode)
	}
	r, _ := do("POST", "/api/setup/admin", `{"username":"admin","password":"long-enough-pw"}`, "", true)
	if r.StatusCode != 200 || len(r.Cookies()) == 0 {
		t.Fatalf("create admin: %d", r.StatusCode)
	}
	cookie := r.Cookies()[0].Name + "=" + r.Cookies()[0].Value
	if r, _ := do("POST", "/api/setup/admin", `{"username":"x","password":"long-enough-pw"}`, "", true); r.StatusCode != 409 {
		t.Fatalf("second admin: %d", r.StatusCode)
	}
	if r, _ := do("GET", "/api/instances", "", "", false); r.StatusCode != 401 {
		t.Fatalf("no cookie: %d", r.StatusCode)
	}
	r, out := do("POST", "/api/instances", `{"name":"Ouders","mode":"app"}`, cookie, true)
	if r.StatusCode != 200 || !strings.HasPrefix(out["connection_key"].(string), "hfk1_") {
		t.Fatalf("add instance: %d %v", r.StatusCode, out)
	}
	if r, _ := do("POST", "/api/instances", `{"name":"ouders","mode":"app"}`, cookie, true); r.StatusCode != 400 {
		t.Fatalf("duplicate name: %d", r.StatusCode)
	}
	if r, _ := do("POST", "/api/login", `{"username":"admin","password":"wrong-password"}`, "", true); r.StatusCode != 401 {
		t.Fatalf("wrong password: %d", r.StatusCode)
	}
	if r, _ := do("POST", "/api/login", `{"username":"admin","password":"long-enough-pw"}`, "", true); r.StatusCode != 200 {
		t.Fatalf("login: %d", r.StatusCode)
	}
}

func TestDirectInstance(t *testing.T) {
	m := newTestManager(t)
	fake := hatest.New(t)
	srv := httptest.NewServer(m.Handler())
	defer srv.Close()
	_ = m.store.Update(func(d *Data) error { d.AdminUser, d.AdminHash = "a", "x"; return nil })
	cookie := cookieName + "=" + m.sessions.create()

	body := `{"name":"Kantoor","mode":"direct","url":"` + fake.URL + `","token":"` + hatest.Token + `"}`
	req, _ := http.NewRequest("POST", srv.URL+"/api/instances", strings.NewReader(body))
	req.Header.Set("X-HassFleet", "1")
	req.Header.Set("Cookie", cookie)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("add direct: %d %v", resp.StatusCode, out)
	}
	id := out["id"].(string)
	waitFor(t, "direct status", func() bool { v := m.testView(id); return v.Online && v.Status != nil })

	// The token is stored encrypted, not in plain text.
	m.store.View(func(d *Data) {
		if strings.Contains(d.instance(id).EncToken, hatest.Token) {
			t.Fatal("token stored in plain text")
		}
	})
}
