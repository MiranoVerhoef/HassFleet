package manager

import "testing"

func TestValidAddress(t *testing.T) {
	ok := map[string]string{
		"hassfleet.example.com":        "hassfleet.example.com:7443",
		" hassfleet.example.com:9000 ": "hassfleet.example.com:9000",
		"https://hf.example.com/setup": "hf.example.com:7443",
		"192.168.1.20":                 "192.168.1.20:7443",
		"fd00::5":                      "[fd00::5]:7443",
		"[fd00::5]:7000":               "[fd00::5]:7000",
	}
	for in, want := range ok {
		got, err := validAddress(in, "7443")
		if err != nil || got != want {
			t.Errorf("validAddress(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"", "   ", "http://", "bad host:7443"} {
		if got, err := validAddress(in, "7443"); err == nil {
			t.Errorf("validAddress(%q) = %q, want an error", in, got)
		}
	}
}
