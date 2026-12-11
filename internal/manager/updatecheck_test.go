package manager

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/MiranoVerhoef/HassFleet/internal/connector"
	"github.com/MiranoVerhoef/HassFleet/internal/enroll"
	"github.com/MiranoVerhoef/HassFleet/internal/ha"
	"github.com/MiranoVerhoef/HassFleet/internal/hatest"
)

func TestCheckUpdatesThroughConnector(t *testing.T) {
	m := newTestManager(t)
	fake := hatest.New(t)
	id, keyText := addInstance(t, m, "Thuis")
	key, _ := enroll.Decode(keyText)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c := &connector.Connector{Key: key, Client: ha.New(fake.URL, hatest.Token), Mode: "app", StatePath: filepath.Join(t.TempDir(), "s.json"), Version: "test"}
	go func() { _ = c.Run(ctx) }()
	waitFor(t, "online", func() bool { return m.testView(id).Online })

	if err := m.checkUpdates(id); err != nil {
		t.Fatal(err)
	}
	if got := fake.Checks(); len(got) != 2 || got[0] != "store" || got[1] != "entities" {
		t.Fatalf("checks = %v", got)
	}

	in, _, _ := m.findInstance(id)
	if err := m.skip(in, []string{"update.synology_drive_server_update"}); err != nil {
		t.Fatal(err)
	}
	if !fake.Skipped("update.synology_drive_server_update") {
		t.Fatal("skip did not reach Home Assistant")
	}
	if err := m.skip(in, []string{"light.kitchen"}); err == nil {
		t.Fatal("the connector skipped something that is not an update")
	}
}

// A token of a user who is not an administrator cannot reload the app store;
// the update entities are refreshed anyway and the note says why.
func TestCheckUpdatesNotAdmin(t *testing.T) {
	m := newTestManager(t)
	fake := hatest.New(t)
	id, keyText := addInstance(t, m, "Thuis")
	key, _ := enroll.Decode(keyText)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c := &connector.Connector{Key: key, Client: ha.New(fake.URL, hatest.UserToken), Mode: "docker", StatePath: filepath.Join(t.TempDir(), "s.json"), Version: "test"}
	go func() { _ = c.Run(ctx) }()
	waitFor(t, "online", func() bool { return m.testView(id).Online })

	if err := m.checkUpdates(id); !errors.Is(err, ha.ErrNotAdmin) {
		t.Fatalf("err = %v, want ErrNotAdmin", err)
	}
	if got := fake.Checks(); len(got) != 1 || got[0] != "entities" {
		t.Fatalf("checks = %v", got)
	}
}

func TestConnectorBehind(t *testing.T) {
	upd := func(latest string) *ha.Status {
		return &ha.Status{Updates: []ha.Update{{EntityID: "update.hassfleet_connector_update", Latest: latest}}}
	}
	cases := []struct {
		mode, conn, mgr string
		st              *ha.Status
		want            bool
	}{
		{"app", "0.2.0", "0.6.0", upd("0.3.0"), true}, // store is stale
		{"app", "0.2.0", "0.6.0", upd("0.6.0"), false},
		{"app", "0.2.0", "0.6.0", &ha.Status{}, true},
		{"app", "0.6.0", "0.6.0", &ha.Status{}, false},
		{"docker", "0.2.0", "0.6.0", &ha.Status{}, false},
		{"app", "0.2.0", "dev", &ha.Status{}, false},
		{"app", "0.2.0", "0.10.0", upd("0.9.0"), true},
	}
	for _, c := range cases {
		if got := connectorBehind(c.mode, c.conn, c.mgr, c.st); got != c.want {
			t.Errorf("connectorBehind(%s, %s, %s) = %v", c.mode, c.conn, c.mgr, got)
		}
	}
}
