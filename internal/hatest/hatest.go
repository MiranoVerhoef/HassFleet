// Package hatest is a fake Home Assistant for tests: REST states, update
// installs and the websocket commands HassFleet uses.
package hatest

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/gorilla/websocket"
)

// Token is the access token the fake accepts.
const Token = "test-token"

// Fake is a fake Home Assistant handler.
type Fake struct {
	http.Handler
	mu        sync.Mutex
	installed []map[string]any
	notified  []map[string]any
	checks    []string
}

// Checks returns the update checks so far: "store" for an app store reload,
// "entities" for an update_entity call.
func (s *Fake) Checks() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.checks...)
}

// Notified returns the notify calls so far, with "service" added.
func (s *Fake) Notified() []map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]map[string]any(nil), s.notified...)
}

// Server is a running fake Home Assistant.
type Server struct {
	*httptest.Server
	*Fake
}

// Installed returns the bodies of update.install calls so far.
func (s *Fake) Installed() []map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]map[string]any(nil), s.installed...)
}

func states() []map[string]any {
	upd := func(id, title, inst, latest string, on bool, feat int, picture string) map[string]any {
		st := "off"
		if on {
			st = "on"
		}
		a := map[string]any{"title": title, "installed_version": inst, "latest_version": latest, "supported_features": feat, "in_progress": false, "release_url": "https://example.com/notes"}
		if picture != "" {
			a["entity_picture"] = picture
		}
		return map[string]any{"entity_id": id, "state": st, "attributes": a}
	}
	return []map[string]any{
		{"entity_id": "light.kitchen", "state": "on", "attributes": map[string]any{}},
		upd("update.home_assistant_core_update", "Home Assistant Core", "2026.11.3", "2026.12.1", true, 1|8|16, ""),
		upd("update.home_assistant_operating_system_update", "Home Assistant Operating System", "17.1", "17.2", true, 1|4|16, ""),
		upd("update.home_assistant_supervisor_update", "Home Assistant Supervisor", "2026.12.0", "2026.12.0", false, 1, ""),
		upd("update.zigbee2mqtt_update", "Zigbee2MQTT", "2.6.1", "2.7.0", true, 1|8, "/api/hassio/addons/45df7312_zigbee2mqtt/icon"),
		upd("update.mushroom_update", "Mushroom", "4.5.0", "4.5.0", false, 1, ""),
	}
}

// New starts a fake Home Assistant; it is closed when the test ends.
func New(t *testing.T) *Server {
	f := NewFake()
	s := &Server{Server: httptest.NewServer(f), Fake: f}
	t.Cleanup(s.Close)
	return s
}

// NewFake returns the fake as a plain handler, e.g. for a dev server.
func NewFake() *Fake {
	s := &Fake{}
	mux := http.NewServeMux()
	auth := func(h http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer "+Token {
				http.Error(w, "401: Unauthorized", http.StatusUnauthorized)
				return
			}
			h(w, r)
		}
	}
	mux.HandleFunc("GET /api/config", auth(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"version": "2026.11.3", "location_name": "Thuis", "time_zone": "Europe/Amsterdam",
			"external_url": "https://thuis.example.nl", "internal_url": nil,
			"components": []string{"template", "sensor.template", "mqtt", "zha", "backup"},
		})
	}))
	mux.HandleFunc("GET /api/states", auth(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(states())
	}))
	mux.HandleFunc("GET /api/services", auth(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode([]map[string]any{
			{"domain": "light", "services": map[string]any{"turn_on": map[string]any{}}},
			{"domain": "notify", "services": map[string]any{"mobile_app_pixel": map[string]any{}, "persistent_notification": map[string]any{}, "send_message": map[string]any{}}},
		})
	}))
	mux.HandleFunc("POST /api/services/notify/{service}", auth(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		body["service"] = r.PathValue("service")
		s.mu.Lock()
		s.notified = append(s.notified, body)
		s.mu.Unlock()
		_, _ = w.Write([]byte("[]"))
	}))
	mux.HandleFunc("POST /api/services/homeassistant/update_entity", auth(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.checks = append(s.checks, "entities")
		s.mu.Unlock()
		_, _ = w.Write([]byte("[]"))
	}))
	mux.HandleFunc("POST /api/services/update/install", auth(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		s.mu.Lock()
		s.installed = append(s.installed, body)
		s.mu.Unlock()
		_, _ = w.Write([]byte("[]"))
	}))
	up := websocket.Upgrader{}
	mux.HandleFunc("/api/websocket", func(w http.ResponseWriter, r *http.Request) {
		c, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer c.Close()
		_ = c.WriteJSON(map[string]string{"type": "auth_required"})
		var a struct {
			Type        string `json:"type"`
			AccessToken string `json:"access_token"`
		}
		if c.ReadJSON(&a) != nil || a.AccessToken != Token {
			_ = c.WriteJSON(map[string]string{"type": "auth_invalid"})
			return
		}
		_ = c.WriteJSON(map[string]string{"type": "auth_ok"})
		for {
			var msg map[string]any
			if c.ReadJSON(&msg) != nil {
				return
			}
			res := map[string]any{"id": msg["id"], "type": "result", "success": true}
			switch msg["type"] {
			case "repairs/list_issues":
				res["result"] = map[string]any{"issues": []map[string]any{
					{"domain": "template", "issue_id": "deprecated_yaml", "translation_key": "deprecated_yaml", "translation_placeholders": map[string]string{"name": "sensor.power"}, "severity": "warning", "ignored": false},
					{"domain": "hue", "issue_id": "old", "translation_key": "old", "severity": "error", "ignored": true},
				}}
			case "frontend/get_translations":
				res["result"] = map[string]any{"resources": map[string]string{
					"component.template.issues.deprecated_yaml.title": "Template {name} still uses YAML",
				}}
			case "config_entries/get":
				res["result"] = []map[string]any{
					{"entry_id": "e1", "domain": "solaredge", "title": "SolarEdge", "state": "setup_retry", "reason": "Could not connect to the SolarEdge API", "disabled_by": nil},
					{"entry_id": "e2", "domain": "hue", "title": "Hue Bridge", "state": "loaded", "disabled_by": nil},
					{"entry_id": "e3", "domain": "cast", "title": "Old cast", "state": "setup_error", "disabled_by": "user"},
				}
			case "supervisor/api":
				if msg["endpoint"] == "/store/reload" && msg["method"] == "post" {
					s.mu.Lock()
					s.checks = append(s.checks, "store")
					s.mu.Unlock()
					res["result"] = map[string]any{}
				} else {
					res["success"] = false
					res["error"] = map[string]string{"code": "unknown_error", "message": "not in the fake"}
				}
			case "backup/info":
				res["result"] = map[string]any{"backups": []map[string]any{
					{"backup_id": "a", "date": "2026-12-01T03:00:00Z"},
					{"backup_id": "b", "date": "2026-12-09T03:00:00Z"},
				}}
			default:
				res["success"] = false
				res["error"] = map[string]string{"code": "unknown_command", "message": "Unknown command."}
			}
			_ = c.WriteJSON(res)
		}
	})
	s.Handler = mux
	return s
}
