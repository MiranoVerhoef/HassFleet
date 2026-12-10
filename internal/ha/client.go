// Package ha talks to one Home Assistant instance: it reads versions,
// pending updates, Repairs and backups, and installs updates. It is used by
// the connector (inside an instance) and by the manager for direct mode.
package ha

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/gorilla/websocket"
)

// Update feature flags from Home Assistant's UpdateEntityFeature.
const (
	featureInstall = 1
	featureBackup  = 8
)

// Client is a small Home Assistant API client.
type Client struct {
	BaseURL string // http://supervisor/core inside an app, else http(s)://host:8123
	WSURL   string
	Token   string
	// SupervisorURL is set inside an app ("http://supervisor"); it adds
	// install type and machine details. Empty outside an app.
	SupervisorURL string

	http    *http.Client
	install *http.Client
}

// Update is one available update.
type Update struct {
	EntityID       string `json:"entity_id"`
	Title          string `json:"title"`
	Installed      string `json:"installed"`
	Latest         string `json:"latest"`
	ReleaseURL     string `json:"release_url,omitempty"`
	Kind           string `json:"kind"` // core, os, supervisor, app, other
	InProgress     bool   `json:"in_progress"`
	SupportsBackup bool   `json:"supports_backup"`
	CanInstall     bool   `json:"can_install"`
}

// Issue is one open repair.
type Issue struct {
	Domain       string `json:"domain"`
	IssueID      string `json:"issue_id"`
	Title        string `json:"title"`
	Severity     string `json:"severity"`
	LearnMoreURL string `json:"learn_more_url,omitempty"`
}

// BackupInfo summarises the backups Home Assistant knows about.
type BackupInfo struct {
	Available  bool       `json:"available"`
	Count      int        `json:"count"`
	LastBackup *time.Time `json:"last_backup,omitempty"`
}

// Status is everything the dashboard shows for one instance.
type Status struct {
	Version      string     `json:"version"`
	LocationName string     `json:"location_name"`
	InstallType  string     `json:"install_type"`
	Machine      string     `json:"machine,omitempty"`
	Updates      []Update   `json:"updates"`
	Issues       []Issue    `json:"issues"`
	Backup       BackupInfo `json:"backup"`
	CheckedAt    time.Time  `json:"checked_at"`
	Warnings     []string   `json:"warnings,omitempty"`

	// Details for the instance page. Older connectors leave them empty.
	ExternalURL       string    `json:"external_url,omitempty"`
	InternalURL       string    `json:"internal_url,omitempty"`
	TimeZone          string    `json:"time_zone,omitempty"`
	Integrations      int       `json:"integrations,omitempty"`
	Entities          int       `json:"entities,omitempty"`
	OSVersion         string    `json:"os_version,omitempty"`
	SupervisorVersion string    `json:"supervisor_version,omitempty"`
	Host              *HostInfo `json:"host,omitempty"`

	// Integrations that failed to set up. Nil from older connectors.
	FailedEntries []FailedEntry `json:"failed_entries,omitempty"`
}

// FailedEntry is a configured integration that is not running because
// setting it up failed.
type FailedEntry struct {
	EntryID string `json:"entry_id"`
	Domain  string `json:"domain"`
	Title   string `json:"title"`
	State   string `json:"state"` // setup_error, setup_retry, migration_error, failed_unload
	Reason  string `json:"reason,omitempty"`
}

// failedStates are config entry states that mean an integration is not
// working. Disabled entries are "not_loaded" and do not count.
var failedStates = map[string]bool{"setup_error": true, "setup_retry": true, "migration_error": true, "failed_unload": true}

// HostInfo comes from the Supervisor; only on OS and Supervised installs.
type HostInfo struct {
	Hostname  string  `json:"hostname,omitempty"`
	OS        string  `json:"os,omitempty"`
	DiskTotal float64 `json:"disk_total,omitempty"` // GB
	DiskUsed  float64 `json:"disk_used,omitempty"`  // GB
}

// New returns a client for baseURL using a long-lived or Supervisor token.
func New(baseURL, token string) *Client {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	base = strings.TrimSuffix(base, "/api")
	var ws string
	if base == "http://supervisor/core" {
		ws = "ws://supervisor/core/websocket"
	} else {
		switch {
		case strings.HasPrefix(base, "https://"):
			ws = "wss://" + strings.TrimPrefix(base, "https://")
		case strings.HasPrefix(base, "http://"):
			ws = "ws://" + strings.TrimPrefix(base, "http://")
		default:
			ws = "ws://" + base
			base = "http://" + base
		}
		ws += "/api/websocket"
	}
	return &Client{
		BaseURL: base,
		WSURL:   ws,
		Token:   token,
		http:    &http.Client{Timeout: 30 * time.Second},
		// Installing can take a long time and Core restarts mid-call.
		install: &http.Client{Timeout: 60 * time.Minute},
	}
}

func (c *Client) do(ctx context.Context, hc *http.Client, method, url string, body any, out any) error {
	var rd io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return fmt.Errorf("home assistant refused the token (%d)", resp.StatusCode)
	}
	if resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("%s %s: %d %s", method, url, resp.StatusCode, strings.TrimSpace(string(msg)))
	}
	if out == nil {
		_, _ = io.Copy(io.Discard, resp.Body)
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

type stateObj struct {
	EntityID   string         `json:"entity_id"`
	State      string         `json:"state"`
	Attributes map[string]any `json:"attributes"`
}

func str(m map[string]any, k string) string {
	if v, ok := m[k].(string); ok {
		return v
	}
	return ""
}

// Check verifies the URL and token by reading /api/config.
func (c *Client) Check(ctx context.Context) (version string, err error) {
	var cfg struct {
		Version string `json:"version"`
	}
	if err := c.do(ctx, c.http, "GET", c.BaseURL+"/api/config", nil, &cfg); err != nil {
		return "", err
	}
	if cfg.Version == "" {
		return "", errors.New("this does not look like a Home Assistant API")
	}
	return cfg.Version, nil
}

// NotifyServicePattern is what a notify service name may look like. Only
// these services can be called to send a message.
var NotifyServicePattern = regexp.MustCompile(`^[a-z0-9_]{1,100}$`)

// NotifyServices lists the instance's notify services, e.g. "mobile_app_pixel".
func (c *Client) NotifyServices(ctx context.Context) ([]string, error) {
	var domains []struct {
		Domain   string                     `json:"domain"`
		Services map[string]json.RawMessage `json:"services"`
	}
	if err := c.do(ctx, c.http, "GET", c.BaseURL+"/api/services", nil, &domains); err != nil {
		return nil, err
	}
	out := []string{}
	for _, d := range domains {
		if d.Domain != "notify" {
			continue
		}
		for name := range d.Services {
			if NotifyServicePattern.MatchString(name) {
				out = append(out, name)
			}
		}
	}
	sort.Strings(out)
	return out, nil
}

// Notify sends a message with notify.<service>.
func (c *Client) Notify(ctx context.Context, service, title, message string) error {
	if !NotifyServicePattern.MatchString(service) {
		return fmt.Errorf("not a notify service: %q", service)
	}
	body := map[string]any{"title": title, "message": message}
	return c.do(ctx, c.http, "POST", c.BaseURL+"/api/services/notify/"+service, body, nil)
}

// CheckUpdates asks Home Assistant to look for new versions now, like the
// "Check for updates" menu item: on HA OS and Supervised it reloads the app
// store (new app versions otherwise show up only after the Supervisor's own,
// infrequent check), then it refreshes every update entity. It reports
// whether there was a Supervisor to ask.
func (c *Client) CheckUpdates(ctx context.Context) (bool, error) {
	supervisor := false
	ws, err := c.dialWS(ctx)
	if err != nil {
		return false, err
	}
	err = ws.call(map[string]any{"type": "supervisor/api", "endpoint": "/store/reload", "method": "post"}, nil)
	ws.c.Close()
	switch {
	case err == nil:
		supervisor = true
	case strings.HasPrefix(err.Error(), "unknown_command"):
		// Container or Core install: no Supervisor, no app store.
	default:
		return false, fmt.Errorf("reload the app store: %v", err)
	}
	var states []struct {
		EntityID string `json:"entity_id"`
	}
	if err := c.do(ctx, c.http, "GET", c.BaseURL+"/api/states", nil, &states); err != nil {
		return supervisor, err
	}
	var ids []string
	for _, s := range states {
		if strings.HasPrefix(s.EntityID, "update.") {
			ids = append(ids, s.EntityID)
		}
	}
	if len(ids) == 0 {
		return supervisor, nil
	}
	body := map[string]any{"entity_id": ids}
	return supervisor, c.do(ctx, c.http, "POST", c.BaseURL+"/api/services/homeassistant/update_entity", body, nil)
}

// Status gathers the full status of the instance.
func (c *Client) Status(ctx context.Context) (*Status, error) {
	st := &Status{CheckedAt: time.Now().UTC(), Updates: []Update{}, Issues: []Issue{}}

	var cfg struct {
		Version      string   `json:"version"`
		LocationName string   `json:"location_name"`
		ExternalURL  *string  `json:"external_url"`
		InternalURL  *string  `json:"internal_url"`
		TimeZone     string   `json:"time_zone"`
		Components   []string `json:"components"`
	}
	if err := c.do(ctx, c.http, "GET", c.BaseURL+"/api/config", nil, &cfg); err != nil {
		return nil, err
	}
	st.Version, st.LocationName, st.TimeZone = cfg.Version, cfg.LocationName, cfg.TimeZone
	if cfg.ExternalURL != nil {
		st.ExternalURL = *cfg.ExternalURL
	}
	if cfg.InternalURL != nil {
		st.InternalURL = *cfg.InternalURL
	}
	// Count integrations, not platforms ("sensor.template" belongs to "template").
	domains := map[string]bool{}
	for _, comp := range cfg.Components {
		if i := strings.IndexByte(comp, '.'); i >= 0 {
			comp = comp[i+1:]
		}
		domains[comp] = true
	}
	st.Integrations = len(domains)

	var states []stateObj
	if err := c.do(ctx, c.http, "GET", c.BaseURL+"/api/states", nil, &states); err != nil {
		return nil, err
	}
	st.Entities = len(states)
	hasOS, hasSupervisor := false, false
	for _, s := range states {
		if !strings.HasPrefix(s.EntityID, "update.") {
			continue
		}
		kind := classify(s)
		if kind == "os" {
			hasOS = true
		}
		if kind == "supervisor" {
			hasSupervisor = true
		}
		if s.State != "on" {
			continue
		}
		feat := 0
		if f, ok := s.Attributes["supported_features"].(float64); ok {
			feat = int(f)
		}
		title := str(s.Attributes, "title")
		if title == "" {
			title = str(s.Attributes, "friendly_name")
		}
		inProgress := false
		switch v := s.Attributes["in_progress"].(type) {
		case bool:
			inProgress = v
		case float64:
			inProgress = true
		}
		st.Updates = append(st.Updates, Update{
			EntityID:       s.EntityID,
			Title:          title,
			Installed:      str(s.Attributes, "installed_version"),
			Latest:         str(s.Attributes, "latest_version"),
			ReleaseURL:     str(s.Attributes, "release_url"),
			Kind:           kind,
			InProgress:     inProgress,
			SupportsBackup: feat&featureBackup != 0,
			CanInstall:     feat&featureInstall != 0,
		})
	}
	sort.Slice(st.Updates, func(i, j int) bool {
		if kindOrder(st.Updates[i].Kind) != kindOrder(st.Updates[j].Kind) {
			return kindOrder(st.Updates[i].Kind) > kindOrder(st.Updates[j].Kind)
		}
		return st.Updates[i].Title < st.Updates[j].Title
	})

	switch {
	case hasOS:
		st.InstallType = "Home Assistant OS"
	case hasSupervisor:
		st.InstallType = "Supervised"
	default:
		st.InstallType = "Container"
	}
	if c.SupervisorURL != "" {
		var info struct {
			Data struct {
				HassOS     *string `json:"hassos"`
				Machine    string  `json:"machine"`
				Supervisor string  `json:"supervisor"`
			} `json:"data"`
		}
		if err := c.do(ctx, c.http, "GET", c.SupervisorURL+"/info", nil, &info); err == nil {
			if info.Data.HassOS != nil {
				st.InstallType = "Home Assistant OS"
				st.OSVersion = *info.Data.HassOS
			} else {
				st.InstallType = "Supervised"
			}
			st.Machine, st.SupervisorVersion = info.Data.Machine, info.Data.Supervisor
		}
		var host struct {
			Data struct {
				Hostname  string  `json:"hostname"`
				OS        string  `json:"operating_system"`
				DiskTotal float64 `json:"disk_total"`
				DiskUsed  float64 `json:"disk_used"`
			} `json:"data"`
		}
		if err := c.do(ctx, c.http, "GET", c.SupervisorURL+"/host/info", nil, &host); err == nil {
			st.Host = &HostInfo{Hostname: host.Data.Hostname, OS: host.Data.OS, DiskTotal: host.Data.DiskTotal, DiskUsed: host.Data.DiskUsed}
		}
	}

	if err := c.wsDetails(ctx, st); err != nil {
		st.Warnings = append(st.Warnings, "Repairs and backups unavailable: "+err.Error())
	}
	return st, nil
}

func classify(s stateObj) string {
	switch s.EntityID {
	case "update.home_assistant_core_update":
		return "core"
	case "update.home_assistant_operating_system_update":
		return "os"
	case "update.home_assistant_supervisor_update":
		return "supervisor"
	}
	if strings.HasPrefix(str(s.Attributes, "entity_picture"), "/api/hassio/addons/") {
		return "app"
	}
	return "other"
}

// kindOrder: higher sorts first in the list and installs last.
func kindOrder(k string) int {
	switch k {
	case "os":
		return 4
	case "core":
		return 3
	case "supervisor":
		return 2
	case "app":
		return 1
	}
	return 0
}

type wsConn struct {
	c  *websocket.Conn
	id int
}

func (w *wsConn) call(msg map[string]any, out any) error {
	w.id++
	msg["id"] = w.id
	if err := w.c.WriteJSON(msg); err != nil {
		return err
	}
	for {
		var resp struct {
			ID      int             `json:"id"`
			Type    string          `json:"type"`
			Success bool            `json:"success"`
			Result  json.RawMessage `json:"result"`
			Error   *struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := w.c.ReadJSON(&resp); err != nil {
			return err
		}
		if resp.ID != w.id || resp.Type != "result" {
			continue
		}
		if !resp.Success {
			if resp.Error != nil {
				return fmt.Errorf("%s: %s", resp.Error.Code, resp.Error.Message)
			}
			return errors.New("command failed")
		}
		if out == nil {
			return nil
		}
		return json.Unmarshal(resp.Result, out)
	}
}

func (c *Client) dialWS(ctx context.Context) (*wsConn, error) {
	d := websocket.Dialer{HandshakeTimeout: 15 * time.Second}
	conn, _, err := d.DialContext(ctx, c.WSURL, nil)
	if err != nil {
		return nil, err
	}
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetReadDeadline(dl)
	} else {
		_ = conn.SetReadDeadline(time.Now().Add(60 * time.Second))
	}
	var hello struct {
		Type string `json:"type"`
	}
	if err := conn.ReadJSON(&hello); err != nil || hello.Type != "auth_required" {
		conn.Close()
		return nil, errors.New("unexpected websocket greeting")
	}
	if err := conn.WriteJSON(map[string]string{"type": "auth", "access_token": c.Token}); err != nil {
		conn.Close()
		return nil, err
	}
	if err := conn.ReadJSON(&hello); err != nil || hello.Type != "auth_ok" {
		conn.Close()
		return nil, errors.New("websocket authentication failed")
	}
	return &wsConn{c: conn}, nil
}

func (c *Client) wsDetails(ctx context.Context, st *Status) error {
	ws, err := c.dialWS(ctx)
	if err != nil {
		return err
	}
	defer ws.c.Close()

	var issues struct {
		Issues []struct {
			Domain         string            `json:"domain"`
			IssueID        string            `json:"issue_id"`
			TranslationKey string            `json:"translation_key"`
			Placeholders   map[string]string `json:"translation_placeholders"`
			Severity       string            `json:"severity"`
			Ignored        bool              `json:"ignored"`
			LearnMoreURL   string            `json:"learn_more_url"`
		} `json:"issues"`
	}
	if err := ws.call(map[string]any{"type": "repairs/list_issues"}, &issues); err != nil {
		return err
	}
	domains := map[string]bool{}
	for _, is := range issues.Issues {
		if !is.Ignored {
			domains[is.Domain] = true
		}
	}
	titles := map[string]string{}
	if len(domains) > 0 {
		list := make([]string, 0, len(domains))
		for d := range domains {
			list = append(list, d)
		}
		var tr struct {
			Resources map[string]string `json:"resources"`
		}
		if err := ws.call(map[string]any{
			"type": "frontend/get_translations", "language": "en",
			"category": "issues", "integration": list,
		}, &tr); err == nil {
			titles = tr.Resources
		}
	}
	for _, is := range issues.Issues {
		if is.Ignored {
			continue
		}
		key := is.TranslationKey
		if key == "" {
			key = is.IssueID
		}
		title := titles["component."+is.Domain+".issues."+key+".title"]
		if title == "" {
			title = strings.ReplaceAll(key, "_", " ")
			if title != "" {
				title = strings.ToUpper(title[:1]) + title[1:]
			}
		}
		for k, v := range is.Placeholders {
			title = strings.ReplaceAll(title, "{"+k+"}", v)
		}
		st.Issues = append(st.Issues, Issue{
			Domain: is.Domain, IssueID: is.IssueID, Title: title,
			Severity: is.Severity, LearnMoreURL: is.LearnMoreURL,
		})
	}

	var entries []struct {
		EntryID    string  `json:"entry_id"`
		Domain     string  `json:"domain"`
		Title      string  `json:"title"`
		State      string  `json:"state"`
		Reason     *string `json:"reason"`
		DisabledBy *string `json:"disabled_by"`
	}
	if err := ws.call(map[string]any{"type": "config_entries/get"}, &entries); err == nil {
		st.FailedEntries = []FailedEntry{}
		for _, e := range entries {
			if e.DisabledBy != nil || !failedStates[e.State] {
				continue
			}
			fe := FailedEntry{EntryID: e.EntryID, Domain: e.Domain, Title: e.Title, State: e.State}
			if e.Reason != nil {
				fe.Reason = *e.Reason
			}
			st.FailedEntries = append(st.FailedEntries, fe)
		}
		sort.Slice(st.FailedEntries, func(i, j int) bool { return st.FailedEntries[i].Title < st.FailedEntries[j].Title })
	}

	var bi struct {
		Backups []struct {
			Date time.Time `json:"date"`
		} `json:"backups"`
	}
	if err := ws.call(map[string]any{"type": "backup/info"}, &bi); err == nil {
		st.Backup.Available = true
		st.Backup.Count = len(bi.Backups)
		for _, b := range bi.Backups {
			d := b.Date
			if st.Backup.LastBackup == nil || d.After(*st.Backup.LastBackup) {
				st.Backup.LastBackup = &d
			}
		}
	}
	return nil
}

// Install installs the given updates one by one: apps and other updates
// first, then Supervisor, Core and finally the OS (which reboots). When
// backup is true, Home Assistant takes a backup before each update that
// supports it. Install blocks until all calls have returned.
func (c *Client) Install(ctx context.Context, entityIDs []string, backup bool) error {
	var states []stateObj
	if err := c.do(ctx, c.http, "GET", c.BaseURL+"/api/states", nil, &states); err != nil {
		return err
	}
	byID := map[string]stateObj{}
	for _, s := range states {
		byID[s.EntityID] = s
	}
	type job struct {
		id     string
		kind   string
		backup bool
	}
	var jobs []job
	for _, id := range entityIDs {
		s, ok := byID[id]
		if !ok || !strings.HasPrefix(id, "update.") {
			return fmt.Errorf("unknown update %q", id)
		}
		feat := 0
		if f, ok := s.Attributes["supported_features"].(float64); ok {
			feat = int(f)
		}
		jobs = append(jobs, job{id: id, kind: classify(s), backup: backup && feat&featureBackup != 0})
	}
	// Installing the connector's own update restarts the connector, so it
	// goes after the other apps.
	order := func(j job) int {
		if strings.Contains(j.id, "hassfleet_connector") {
			return 15
		}
		return kindOrder(j.kind) * 10
	}
	sort.SliceStable(jobs, func(i, j int) bool { return order(jobs[i]) < order(jobs[j]) })
	var errs []string
	for _, j := range jobs {
		body := map[string]any{"entity_id": j.id}
		if j.backup {
			body["backup"] = true
		}
		err := c.do(ctx, c.install, "POST", c.BaseURL+"/api/services/update/install", body, nil)
		// Core and OS updates restart Home Assistant, which drops the call.
		if err != nil && j.kind != "core" && j.kind != "os" && j.kind != "supervisor" {
			errs = append(errs, j.id+": "+err.Error())
		}
	}
	if len(errs) > 0 {
		return errors.New(strings.Join(errs, "; "))
	}
	return nil
}
