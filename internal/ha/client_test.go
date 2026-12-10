package ha_test

import (
	"context"
	"testing"

	"github.com/MiranoVerhoef/HassFleet/internal/ha"
	"github.com/MiranoVerhoef/HassFleet/internal/hatest"
)

func TestStatus(t *testing.T) {
	srv := hatest.New(t)
	c := ha.New(srv.URL, hatest.Token)
	st, err := c.Status(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if st.Version != "2026.11.3" || st.LocationName != "Thuis" {
		t.Fatalf("version/location = %q/%q", st.Version, st.LocationName)
	}
	if st.InstallType != "Home Assistant OS" {
		t.Fatalf("install type = %q", st.InstallType)
	}
	if len(st.Updates) != 3 {
		t.Fatalf("updates = %d, want 3: %+v", len(st.Updates), st.Updates)
	}
	if st.Updates[0].Kind != "os" || st.Updates[1].Kind != "core" || st.Updates[2].Kind != "app" {
		t.Fatalf("order = %s, %s, %s", st.Updates[0].Kind, st.Updates[1].Kind, st.Updates[2].Kind)
	}
	if !st.Updates[1].SupportsBackup || st.Updates[0].SupportsBackup {
		t.Fatal("backup support flags wrong")
	}
	if len(st.Issues) != 1 || st.Issues[0].Title != "Template sensor.power still uses YAML" {
		t.Fatalf("issues = %+v", st.Issues)
	}
	// Failed integrations; disabled and loaded ones do not count.
	if len(st.FailedEntries) != 1 || st.FailedEntries[0].Domain != "solaredge" || st.FailedEntries[0].State != "setup_retry" || st.FailedEntries[0].Reason == "" {
		t.Fatalf("failed entries = %+v", st.FailedEntries)
	}
	if !st.Backup.Available || st.Backup.Count != 2 || st.Backup.LastBackup == nil || st.Backup.LastBackup.Day() != 9 {
		t.Fatalf("backup = %+v", st.Backup)
	}
	if st.ExternalURL != "https://thuis.example.nl" || st.InternalURL != "" || st.TimeZone != "Europe/Amsterdam" {
		t.Fatalf("urls/tz = %q %q %q", st.ExternalURL, st.InternalURL, st.TimeZone)
	}
	if st.Integrations != 4 || st.Entities == 0 {
		t.Fatalf("integrations = %d (want 4), entities = %d", st.Integrations, st.Entities)
	}
}

func TestBadToken(t *testing.T) {
	srv := hatest.New(t)
	if _, err := ha.New(srv.URL, "wrong").Check(context.Background()); err == nil {
		t.Fatal("expected an error for a wrong token")
	}
}

func TestInstallOrderAndBackup(t *testing.T) {
	srv := hatest.New(t)
	c := ha.New(srv.URL, hatest.Token)
	err := c.Install(context.Background(), []string{
		"update.home_assistant_operating_system_update",
		"update.home_assistant_core_update",
		"update.zigbee2mqtt_update",
	}, true)
	if err != nil {
		t.Fatal(err)
	}
	got := srv.Installed()
	want := []string{"update.zigbee2mqtt_update", "update.home_assistant_core_update", "update.home_assistant_operating_system_update"}
	if len(got) != len(want) {
		t.Fatalf("installed %d updates, want %d", len(got), len(want))
	}
	for i, w := range want {
		if got[i]["entity_id"] != w {
			t.Fatalf("install %d = %v, want %s", i, got[i]["entity_id"], w)
		}
	}
	if got[0]["backup"] != true || got[1]["backup"] != true {
		t.Fatal("expected backup for app and core")
	}
	if _, ok := got[2]["backup"]; ok {
		t.Fatal("OS update does not support backup; flag must not be sent")
	}
}

func TestInstallRejectsUnknown(t *testing.T) {
	srv := hatest.New(t)
	if err := ha.New(srv.URL, hatest.Token).Install(context.Background(), []string{"light.kitchen_x"}, false); err == nil {
		t.Fatal("expected an error for a non-update entity")
	}
}

func TestNewURLs(t *testing.T) {
	cases := map[string][2]string{
		"http://supervisor/core":       {"http://supervisor/core", "ws://supervisor/core/websocket"},
		"http://192.168.1.10:8123/":    {"http://192.168.1.10:8123", "ws://192.168.1.10:8123/api/websocket"},
		"https://abc.ui.nabu.casa/api": {"https://abc.ui.nabu.casa", "wss://abc.ui.nabu.casa/api/websocket"},
		"homeassistant.local:8123":     {"http://homeassistant.local:8123", "ws://homeassistant.local:8123/api/websocket"},
	}
	for in, want := range cases {
		c := ha.New(in, "x")
		if c.BaseURL != want[0] || c.WSURL != want[1] {
			t.Errorf("New(%q) = %q, %q; want %q, %q", in, c.BaseURL, c.WSURL, want[0], want[1])
		}
	}
}
