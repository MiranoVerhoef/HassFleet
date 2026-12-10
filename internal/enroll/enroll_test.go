package enroll

import (
	"strings"
	"testing"
)

func TestKeyRoundTrip(t *testing.T) {
	k := Key{Address: "hassfleet.example.com:7443", Fingerprint: "ab12", InstanceID: "inst", Code: "code"}
	s := k.Encode()
	if !strings.HasPrefix(s, "hfk1_") {
		t.Fatalf("prefix missing: %s", s)
	}
	got, err := Decode("  " + s + "\n")
	if err != nil {
		t.Fatal(err)
	}
	if got != k {
		t.Fatalf("got %+v, want %+v", got, k)
	}
}

func TestDecodeErrors(t *testing.T) {
	for _, s := range []string{"", "abc", "hfk1_!!!", "hfk1_e30"} {
		if _, err := Decode(s); err == nil {
			t.Errorf("Decode(%q) should fail", s)
		}
	}
}
