package config

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A config.json from before linked Pis loads and saves byte for byte, with
// only the settings added that did not exist then.
func TestOldConfigLoadsUnchanged(t *testing.T) {
	dir := t.TempDir()
	old := []byte(`{
  "printers": {
    "CZPX0000X000XK00001": "A1"
  },
  "password_hash": "$2a$10$abcdefghijklmnopqrstuuJ5o0mGQe2Xv3Ty0pY8m3U6w7Jq9a1bC",
  "api_key": "0123456789ABCDEF0123456789ABCDEF",
  "session_secret": "AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8="
}
`)
	path := filepath.Join(dir, FileName)
	if err := os.WriteFile(path, old, 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(c.LinkedPis) != 0 || c.Printers["CZPX0000X000XK00001"] != "A1" {
		t.Fatalf("loaded %+v", c)
	}
	if err := c.Save(); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(path)
	old = bytes.Replace(old, []byte("=\"\n}"), []byte(`=",
  "allow_direct_start": true,
  "allow_students": true,
  "on_by_upgrade": [
    "allow_direct_start",
    "allow_students"
  ]
}`), 1)
	if !bytes.Equal(got, old) {
		t.Errorf("saved config changed:\n%s\nwant\n%s", got, old)
	}
}

func TestLinkedPisRoundTrip(t *testing.T) {
	dir := t.TempDir()
	c, _ := Load(dir)
	pi := LinkedPi{Label: "Pi 2", URL: "http://192.0.2.200", APIKey: "KEY2"}
	if err := c.Update(func(c *Config) { c.LinkedPis = append(c.LinkedPis, pi) }); err != nil {
		t.Fatal(err)
	}
	again, _ := Load(dir)
	if len(again.LinkedPis) != 1 || again.LinkedPis[0] != pi {
		t.Errorf("reloaded %+v", again.LinkedPis)
	}
	if again.LinkedPis[0].Slug() != "pi2" {
		t.Errorf("slug %q", again.LinkedPis[0].Slug())
	}
}

func TestCheckLinkedPi(t *testing.T) {
	existing := []LinkedPi{{Label: "Pi 2", URL: "http://192.0.2.200", APIKey: "K"}}
	ok, err := CheckLinkedPi(LinkedPi{Label: " Pi 3 ", URL: "http://192.0.2.201:8083/ ", APIKey: " KEY "}, existing)
	if err != nil || ok.Label != "Pi 3" || ok.URL != "http://192.0.2.201:8083" || ok.APIKey != "KEY" {
		t.Errorf("good entry: %+v, %v", ok, err)
	}
	for _, tc := range []struct {
		in   LinkedPi
		want string
	}{
		{LinkedPi{Label: "", URL: "http://a", APIKey: "K"}, "label"},
		{LinkedPi{Label: "!!", URL: "http://a", APIKey: "K"}, "letter or digit"},
		{LinkedPi{Label: "Pi 3", URL: "192.0.2.201", APIKey: "K"}, "address"},
		{LinkedPi{Label: "Pi 3", URL: "ftp://a", APIKey: "K"}, "address"},
		{LinkedPi{Label: "Pi 3", URL: "http://a/printer/x", APIKey: "K"}, "address"},
		{LinkedPi{Label: "Pi 3", URL: "http://user:pw@a", APIKey: "K"}, "address"},
		{LinkedPi{Label: "Pi 3", URL: "http://a", APIKey: ""}, "API key"},
		{LinkedPi{Label: "pi-2", URL: "http://a", APIKey: "K"}, "already set up"},
		{LinkedPi{Label: "Pi 3", URL: "HTTP://192.0.2.200", APIKey: "K"}, "already linked"},
	} {
		if _, err := CheckLinkedPi(tc.in, existing); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%+v: err %v, want %q", tc.in, err, tc.want)
		}
	}
}
