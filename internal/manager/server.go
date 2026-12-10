package manager

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"io/fs"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/MiranoVerhoef/HassFleet/internal/enroll"
	"github.com/MiranoVerhoef/HassFleet/internal/ha"
)

//go:embed web
var webFS embed.FS

const cookieName = "hassfleet_session"

// ---- sessions -----------------------------------------------------------

type sessions struct {
	mu       sync.Mutex
	byToken  map[string]time.Time
	failures map[string][]time.Time
}

func newSessions() *sessions {
	return &sessions{byToken: map[string]time.Time{}, failures: map[string][]time.Time{}}
}

func (s *sessions) create() string {
	t := randomToken(32)
	s.mu.Lock()
	s.byToken[t] = time.Now().Add(30 * 24 * time.Hour)
	s.mu.Unlock()
	return t
}

func (s *sessions) valid(t string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	exp, ok := s.byToken[t]
	if ok && time.Now().After(exp) {
		delete(s.byToken, t)
		return false
	}
	return ok
}

func (s *sessions) drop(t string) { s.mu.Lock(); delete(s.byToken, t); s.mu.Unlock() }
func (s *sessions) dropAll()      { s.mu.Lock(); s.byToken = map[string]time.Time{}; s.mu.Unlock() }

// locked reports whether ip had 5 or more failed logins in the last 5 minutes.
func (s *sessions) locked(ip string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	var keep []time.Time
	for _, t := range s.failures[ip] {
		if time.Since(t) < 5*time.Minute {
			keep = append(keep, t)
		}
	}
	s.failures[ip] = keep
	return len(keep) >= 5
}

func (s *sessions) fail(ip string) {
	s.mu.Lock()
	s.failures[ip] = append(s.failures[ip], time.Now())
	s.mu.Unlock()
}

// ---- helpers ------------------------------------------------------------

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}

func readJSON(r *http.Request, v any) error {
	r.Body = http.MaxBytesReader(nil, r.Body, 1<<20)
	if err := json.NewDecoder(r.Body).Decode(v); err != nil {
		return errors.New("invalid request")
	}
	return nil
}

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func (m *Manager) loggedIn(r *http.Request) bool {
	c, err := r.Cookie(cookieName)
	return err == nil && m.sessions.valid(c.Value)
}

func (m *Manager) setSession(w http.ResponseWriter, r *http.Request) {
	secure := r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
	http.SetCookie(w, &http.Cookie{
		Name: cookieName, Value: m.sessions.create(), Path: "/",
		HttpOnly: true, Secure: secure, SameSite: http.SameSiteStrictMode,
		MaxAge: 30 * 24 * 3600,
	})
}

// guard requires a login, and for changes a custom header so another site
// cannot submit forms on the user's behalf.
func (m *Manager) guard(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Header.Get("X-HassFleet") != "1" {
			writeErr(w, http.StatusForbidden, "missing request header")
			return
		}
		if !m.loggedIn(r) {
			writeErr(w, http.StatusUnauthorized, "please log in")
			return
		}
		h(w, r)
	}
}

// ---- HTTP server --------------------------------------------------------

func (m *Manager) serveHTTP() error {
	srv := &http.Server{Addr: m.cfg.HTTPAddr, Handler: m.Handler(), ReadHeaderTimeout: 10 * time.Second}
	return srv.ListenAndServe()
}

// Handler returns the dashboard and API handler.
func (m *Manager) Handler() http.Handler {
	mux := http.NewServeMux()
	static, _ := fs.Sub(webFS, "web")
	files := http.FileServer(http.FS(static))
	mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data:; style-src 'self' 'unsafe-inline' https://fonts.googleapis.com; font-src https://fonts.gstatic.com; frame-ancestors 'none'")
		w.Header().Set("Referrer-Policy", "same-origin")
		if r.URL.Path != "/" && !strings.Contains(r.URL.Path, ".") {
			r.URL.Path = "/"
		}
		files.ServeHTTP(w, r)
	})

	mux.HandleFunc("GET /api/state", m.apiState)
	mux.HandleFunc("POST /api/setup/admin", m.apiSetupAdmin)
	mux.HandleFunc("POST /api/login", m.apiLogin)
	mux.HandleFunc("POST /api/logout", m.apiLogout)

	mux.HandleFunc("POST /api/setup/address", m.guard(m.apiSetupAddress))
	mux.HandleFunc("POST /api/setup/finish", m.guard(m.apiSetupFinish))
	mux.HandleFunc("GET /api/settings", m.guard(m.apiGetSettings))
	mux.HandleFunc("PUT /api/settings", m.guard(m.apiPutSettings))
	mux.HandleFunc("POST /api/password", m.guard(m.apiPassword))
	mux.HandleFunc("GET /api/events", m.guard(m.apiEvents))

	mux.HandleFunc("GET /api/instances", m.guard(m.apiListInstances))
	mux.HandleFunc("POST /api/instances", m.guard(m.apiAddInstance))
	mux.HandleFunc("GET /api/instances/{id}", m.guard(m.apiGetInstance))
	mux.HandleFunc("PATCH /api/instances/{id}", m.guard(m.apiRenameInstance))
	mux.HandleFunc("DELETE /api/instances/{id}", m.guard(m.apiDeleteInstance))
	mux.HandleFunc("POST /api/instances/{id}/key", m.guard(m.apiNewKey))
	mux.HandleFunc("POST /api/instances/{id}/refresh", m.guard(m.apiRefresh))
	mux.HandleFunc("POST /api/instances/{id}/install", m.guard(m.apiInstall))

	return mux
}

// ---- setup & login ------------------------------------------------------

func (m *Manager) apiState(w http.ResponseWriter, r *http.Request) {
	out := map[string]any{"version": m.cfg.Version}
	m.store.View(func(d *Data) {
		out["setup_done"] = d.SetupDone
		out["setup_step"] = d.SetupStep
		out["has_admin"] = d.AdminHash != ""
	})
	in := m.loggedIn(r)
	out["logged_in"] = in
	if in {
		m.store.View(func(d *Data) { out["public_address"] = d.PublicAddress })
		out["fingerprint"] = m.fingerprint
		_, port, _ := net.SplitHostPort(m.cfg.ControlAddr)
		out["control_port"] = port
	}
	writeJSON(w, http.StatusOK, out)
}

func (m *Manager) apiSetupAdmin(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("X-HassFleet") != "1" {
		writeErr(w, http.StatusForbidden, "missing request header")
		return
	}
	var req struct{ Username, Password string }
	if err := readJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	req.Username = strings.TrimSpace(req.Username)
	if req.Username == "" || len(req.Password) < 10 {
		writeErr(w, http.StatusBadRequest, "choose a username and a password of at least 10 characters")
		return
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(req.Password), bcrypt.DefaultCost)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	err = m.store.Update(func(d *Data) error {
		if d.AdminHash != "" {
			return errors.New("an admin account already exists; log in instead")
		}
		d.AdminUser, d.AdminHash, d.SetupStep = req.Username, string(hash), 1
		return nil
	})
	if err != nil {
		writeErr(w, http.StatusConflict, err.Error())
		return
	}
	m.setSession(w, r)
	m.event("info", "", "Admin account created")
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (m *Manager) apiLogin(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("X-HassFleet") != "1" {
		writeErr(w, http.StatusForbidden, "missing request header")
		return
	}
	ip := clientIP(r)
	if m.sessions.locked(ip) {
		writeErr(w, http.StatusTooManyRequests, "too many attempts; wait a few minutes")
		return
	}
	var req struct{ Username, Password string }
	if err := readJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	var user, hash string
	m.store.View(func(d *Data) { user, hash = d.AdminUser, d.AdminHash })
	if hash == "" || req.Username != user || bcrypt.CompareHashAndPassword([]byte(hash), []byte(req.Password)) != nil {
		m.sessions.fail(ip)
		time.Sleep(700 * time.Millisecond)
		writeErr(w, http.StatusUnauthorized, "wrong username or password")
		return
	}
	m.setSession(w, r)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (m *Manager) apiLogout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(cookieName); err == nil {
		m.sessions.drop(c.Value)
	}
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: "", Path: "/", MaxAge: -1})
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// validAddress cleans up the address connectors dial. A missing port gets
// defaultPort, and a pasted URL loses its scheme and path.
func validAddress(a, defaultPort string) (string, error) {
	a = strings.TrimSpace(a)
	a = strings.TrimPrefix(strings.TrimPrefix(a, "https://"), "http://")
	if i := strings.IndexAny(a, "/?#"); i >= 0 {
		a = a[:i]
	}
	if a == "" {
		return "", errors.New("enter a domain or IP address, e.g. hassfleet.example.com")
	}
	if _, _, err := net.SplitHostPort(a); err != nil && defaultPort != "" {
		a = net.JoinHostPort(strings.Trim(a, "[]"), defaultPort)
	}
	host, port, err := net.SplitHostPort(a)
	if err != nil || host == "" || port == "" || strings.ContainsAny(host, " \t") {
		return "", errors.New("enter a domain or IP address, optionally with a port, e.g. hassfleet.example.com:7443")
	}
	return a, nil
}

func (m *Manager) controlPort() string {
	_, port, _ := net.SplitHostPort(m.cfg.ControlAddr)
	return port
}

func (m *Manager) apiSetupAddress(w http.ResponseWriter, r *http.Request) {
	var req struct {
		PublicAddress string `json:"public_address"`
	}
	if err := readJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	addr, err := validAddress(req.PublicAddress, m.controlPort())
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	_ = m.store.Update(func(d *Data) error {
		d.PublicAddress = addr
		if d.SetupStep < 2 {
			d.SetupStep = 2
		}
		return nil
	})
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (m *Manager) apiSetupFinish(w http.ResponseWriter, r *http.Request) {
	_ = m.store.Update(func(d *Data) error { d.SetupDone, d.SetupStep = true, 3; return nil })
	m.event("info", "", "Setup finished")
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (m *Manager) apiGetSettings(w http.ResponseWriter, r *http.Request) {
	out := map[string]any{"fingerprint": m.fingerprint, "version": m.cfg.Version}
	m.store.View(func(d *Data) {
		out["public_address"] = d.PublicAddress
		out["poll_seconds"] = d.PollSeconds
		out["backup_days"] = d.BackupDays
		out["username"] = d.AdminUser
	})
	writeJSON(w, http.StatusOK, out)
}

func (m *Manager) apiPutSettings(w http.ResponseWriter, r *http.Request) {
	var req struct {
		PublicAddress string `json:"public_address"`
		PollSeconds   int    `json:"poll_seconds"`
		BackupDays    int    `json:"backup_days"`
	}
	if err := readJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	addr, err := validAddress(req.PublicAddress, m.controlPort())
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if req.PollSeconds < 30 || req.PollSeconds > 3600 {
		writeErr(w, http.StatusBadRequest, "check interval must be between 30 and 3600 seconds")
		return
	}
	if req.BackupDays < 1 || req.BackupDays > 90 {
		writeErr(w, http.StatusBadRequest, "backup warning must be between 1 and 90 days")
		return
	}
	_ = m.store.Update(func(d *Data) error {
		d.PublicAddress, d.PollSeconds, d.BackupDays = addr, req.PollSeconds, req.BackupDays
		return nil
	})
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (m *Manager) apiPassword(w http.ResponseWriter, r *http.Request) {
	var req struct{ Current, New string }
	if err := readJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if len(req.New) < 10 {
		writeErr(w, http.StatusBadRequest, "the new password needs at least 10 characters")
		return
	}
	var hash string
	m.store.View(func(d *Data) { hash = d.AdminHash })
	if bcrypt.CompareHashAndPassword([]byte(hash), []byte(req.Current)) != nil {
		writeErr(w, http.StatusUnauthorized, "current password is wrong")
		return
	}
	nh, _ := bcrypt.GenerateFromPassword([]byte(req.New), bcrypt.DefaultCost)
	_ = m.store.Update(func(d *Data) error { d.AdminHash = string(nh); return nil })
	m.sessions.dropAll()
	m.setSession(w, r)
	m.event("info", "", "Admin password changed")
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (m *Manager) apiEvents(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	out := make([]Event, len(m.events))
	for i := range m.events {
		out[len(m.events)-1-i] = m.events[i]
	}
	m.mu.Unlock()
	writeJSON(w, http.StatusOK, out)
}

// ---- instances ----------------------------------------------------------

type instanceView struct {
	ID               string     `json:"id"`
	Name             string     `json:"name"`
	Mode             string     `json:"mode"`
	Enrolled         bool       `json:"enrolled"`
	URL              string     `json:"url,omitempty"`
	Online           bool       `json:"online"`
	Since            *time.Time `json:"since,omitempty"`
	LastOK           *time.Time `json:"last_ok,omitempty"`
	LastError        string     `json:"last_error,omitempty"`
	Updating         bool       `json:"updating"`
	ConnectorVersion string     `json:"connector_version,omitempty"`
	Hostname         string     `json:"hostname,omitempty"`
	Remote           string     `json:"remote,omitempty"`
	Status           *ha.Status `json:"status,omitempty"`
	BackupOverdue    bool       `json:"backup_overdue"`
}

func (m *Manager) view(in Instance, backupDays int) instanceView {
	v := instanceView{ID: in.ID, Name: in.Name, Mode: in.Mode, Enrolled: in.Enrolled, URL: in.URL}
	m.mu.Lock()
	defer m.mu.Unlock()
	l := m.live[in.ID]
	if l == nil {
		return v
	}
	if in.Mode == "direct" {
		v.Online = !l.lastOK.IsZero() && l.lastError == ""
	} else {
		v.Online = l.sess != nil
		if !l.since.IsZero() {
			t := l.since
			v.Since = &t
		}
	}
	if !l.lastOK.IsZero() {
		t := l.lastOK
		v.LastOK = &t
	}
	v.LastError, v.Status = l.lastError, l.status
	v.Updating = !l.updating.IsZero()
	v.ConnectorVersion, v.Hostname, v.Remote = l.connectorVersion, l.hostname, l.remote
	if s := l.status; s != nil && s.Backup.Available {
		v.BackupOverdue = s.Backup.LastBackup == nil || time.Since(*s.Backup.LastBackup) > time.Duration(backupDays)*24*time.Hour
	}
	return v
}

func (m *Manager) apiListInstances(w http.ResponseWriter, r *http.Request) {
	var list []Instance
	var days int
	m.store.View(func(d *Data) {
		days = d.BackupDays
		for _, in := range d.Instances {
			list = append(list, *in)
		}
	})
	out := make([]instanceView, 0, len(list))
	for _, in := range list {
		out = append(out, m.view(in, days))
	}
	writeJSON(w, http.StatusOK, out)
}

func (m *Manager) findInstance(id string) (Instance, int, bool) {
	var in Instance
	var days int
	var ok bool
	m.store.View(func(d *Data) {
		days = d.BackupDays
		if p := d.instance(id); p != nil {
			in, ok = *p, true
		}
	})
	return in, days, ok
}

func (m *Manager) apiGetInstance(w http.ResponseWriter, r *http.Request) {
	in, days, ok := m.findInstance(r.PathValue("id"))
	if !ok {
		writeErr(w, http.StatusNotFound, "unknown instance")
		return
	}
	writeJSON(w, http.StatusOK, m.view(in, days))
}

// newCode gives the instance a fresh one-time enrollment code and returns
// the connection key, or an error when no public address is set yet.
func (m *Manager) newCode(d *Data, in *Instance) (string, error) {
	if d.PublicAddress == "" {
		return "", errors.New("set the connector address first (Settings)")
	}
	code := randomToken(24)
	in.CodeHash, in.CodeExpires = hashToken(code), time.Now().Add(7*24*time.Hour)
	return enroll.Key{Address: d.PublicAddress, Fingerprint: m.fingerprint, InstanceID: in.ID, Code: code}.Encode(), nil
}

func (m *Manager) apiAddInstance(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name  string `json:"name"`
		Mode  string `json:"mode"`
		URL   string `json:"url"`
		Token string `json:"token"`
	}
	if err := readJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" || len(req.Name) > 60 {
		writeErr(w, http.StatusBadRequest, "give the instance a name (up to 60 characters)")
		return
	}
	in := &Instance{ID: randomToken(9), Name: req.Name, Mode: req.Mode, Created: time.Now().UTC()}
	switch req.Mode {
	case "app", "docker":
	case "direct":
		c := ha.New(req.URL, strings.TrimSpace(req.Token))
		ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
		_, err := c.Check(ctx)
		cancel()
		if err != nil {
			writeErr(w, http.StatusBadRequest, "could not connect: "+err.Error())
			return
		}
		in.URL, in.EncToken, in.Enrolled = c.BaseURL, m.store.seal(strings.TrimSpace(req.Token)), true
	default:
		writeErr(w, http.StatusBadRequest, "choose how this instance connects")
		return
	}
	var key string
	err := m.store.Update(func(d *Data) error {
		for _, other := range d.Instances {
			if strings.EqualFold(other.Name, in.Name) {
				return errors.New("an instance with this name already exists")
			}
		}
		if in.Mode != "direct" {
			var err error
			if key, err = m.newCode(d, in); err != nil {
				return err
			}
		}
		d.Instances = append(d.Instances, in)
		return nil
	})
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	m.event("info", in.Name, "Instance added ("+in.Mode+")")
	if in.Mode == "direct" {
		go m.refresh(in.ID)
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": in.ID, "connection_key": key})
}

func (m *Manager) apiNewKey(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var key string
	err := m.store.Update(func(d *Data) error {
		in := d.instance(id)
		if in == nil {
			return errors.New("unknown instance")
		}
		if in.Mode == "direct" {
			return errors.New("direct instances do not use a connection key")
		}
		var err error
		key, err = m.newCode(d, in)
		return err
	})
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"connection_key": key})
}

func (m *Manager) apiRenameInstance(w http.ResponseWriter, r *http.Request) {
	var req struct{ Name string }
	if err := readJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" || len(name) > 60 {
		writeErr(w, http.StatusBadRequest, "name must be 1 to 60 characters")
		return
	}
	err := m.store.Update(func(d *Data) error {
		in := d.instance(r.PathValue("id"))
		if in == nil {
			return errors.New("unknown instance")
		}
		in.Name = name
		return nil
	})
	if err != nil {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (m *Manager) apiDeleteInstance(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var name string
	err := m.store.Update(func(d *Data) error {
		for i, in := range d.Instances {
			if in.ID == id {
				name = in.Name
				d.Instances = append(d.Instances[:i], d.Instances[i+1:]...)
				return nil
			}
		}
		return errors.New("unknown instance")
	})
	if err != nil {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	m.mu.Lock()
	if l := m.live[id]; l != nil && l.sess != nil {
		l.sess.Close()
	}
	delete(m.live, id)
	m.mu.Unlock()
	m.event("info", name, "Instance removed")
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (m *Manager) apiRefresh(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if _, _, ok := m.findInstance(id); !ok {
		writeErr(w, http.StatusNotFound, "unknown instance")
		return
	}
	m.refresh(id)
	in, days, _ := m.findInstance(id)
	writeJSON(w, http.StatusOK, m.view(in, days))
}

func (m *Manager) apiInstall(w http.ResponseWriter, r *http.Request) {
	var req struct {
		EntityIDs []string `json:"entity_ids"`
		Backup    bool     `json:"backup"`
	}
	if err := readJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := m.install(r.PathValue("id"), req.EntityIDs, req.Backup); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}
