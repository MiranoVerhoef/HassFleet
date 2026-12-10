package manager

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// Every released version needs its notes in web/release.js, which the
// dashboard shows as What's new.
func TestReleaseNotesForCurrentVersion(t *testing.T) {
	for _, app := range []string{"../../hassfleet/config.yaml", "../../hassfleet-connector/config.yaml"} {
		cfg, err := os.ReadFile(app)
		if err != nil {
			t.Fatal(err)
		}
		m := regexp.MustCompile(`(?m)^version:\s*"?([0-9.]+)"?`).FindSubmatch(cfg)
		if m == nil {
			t.Fatalf("no version in %s", app)
		}
		notes, err := os.ReadFile("web/release.js")
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(notes), `version: "`+string(m[1])+`"`) {
			t.Fatalf("web/release.js has no notes for %s (from %s)", m[1], app)
		}
	}
}
