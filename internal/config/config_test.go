package config

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestRoundTripAndValidate(t *testing.T) {
	c := New()
	c.Streams = append(c.Streams, Stream{ID: "a", Name: "Photos",
		Source:   Endpoint{Kind: "local", Spec: "/a"},
		Targets:  []Target{{ID: "t", Name: "ssd", Endpoint: Endpoint{Kind: "local", Spec: "/b"}}},
		Settings: DefaultSettings()})
	p := filepath.Join(t.TempDir(), "c.yaml")
	if err := c.Save(p); err != nil {
		t.Fatal(err)
	}
	got, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if got.Find("photos") == nil || got.Streams[0].Targets[0].Spec != "/b" {
		t.Fatalf("round trip failed: %+v", got)
	}
	c.Streams = append(c.Streams, c.Streams[0])
	if c.Validate() == nil {
		t.Fatal("expected duplicate error")
	}
}

func TestLegacyInlineTargetsMigrate(t *testing.T) {
	legacy := `version: 1
streams:
  - id: a
    name: Photos
    source: {kind: local, spec: /src}
    targets:
      - {id: t1, name: ssd, kind: local, spec: /b}
    settings: {}
  - id: b
    name: Docs
    source: {kind: local, spec: /docs}
    targets:
      - {id: t1, name: ssd, kind: local, spec: /b}
      - {id: t2, name: ssd, kind: smb, spec: ":smb,host='h':x"}
    settings: {}
`
	c, err := Parse([]byte(legacy))
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Targets) != 2 {
		t.Fatalf("shared target must register once, got %+v", c.Targets)
	}
	if c.Targets[1].Name != "ssd (2)" || c.Targets[1].Type != TypeNAS {
		t.Fatalf("clash not resolved / type not guessed: %+v", c.Targets[1])
	}
	if got := c.Find("Docs").Targets[1].Name; got != "ssd (2)" {
		t.Fatalf("stream copy not resolved: %q", got)
	}
	p := filepath.Join(t.TempDir(), "c.yaml")
	if err := c.Save(p); err != nil {
		t.Fatal(err)
	}
	again, err := Load(p)
	if err != nil || len(again.Targets) != 2 || len(again.Find("Docs").Targets) != 2 {
		t.Fatalf("reload after migration failed: %v %+v", err, again)
	}
}

func TestRemoveTargetRefusesWhileUsed(t *testing.T) {
	c := New()
	tg := Target{ID: "t", Name: "ssd", Endpoint: Endpoint{Kind: "local", Spec: "/b"}}
	c.Streams = []Stream{{ID: "a", Name: "P", Source: Endpoint{Spec: "/a"}, Targets: []Target{tg}}}
	c.Normalize()
	if c.RemoveTarget("t") == nil {
		t.Fatal("must refuse to remove a target that a stream uses")
	}
	c.Streams[0].Targets = nil
	if err := c.RemoveTarget("t"); err != nil || len(c.Targets) != 0 {
		t.Fatalf("unused target should be removable: %v", err)
	}
}

func TestStreamSettingsFallBackToDefaults(t *testing.T) {
	const base = `version: 1
defaults:
  max_delete_percent: 35
  bandwidth_limit: 5M
targets:
  - {id: t, name: ssd, kind: local, spec: /b}
streams:
  - id: a
    name: Photos
    source: {kind: local, spec: /a}
    targets: [t]
`
	inherited := DefaultSettings()
	inherited.MaxDeletePercent, inherited.BandwidthLimit = 35, "5M"

	partial := inherited
	partial.TrashRetentionDays, partial.Excludes = 7, []string{"*.tmp"}

	zeroed := inherited
	zeroed.TrashRetentionDays, zeroed.MaxDeletePercent, zeroed.Transfers = 0, 0, 0
	zeroed.MirrorConfig, zeroed.BandwidthLimit, zeroed.Excludes = false, "", []string{}

	tests := []struct {
		name     string
		settings string // appended to the stream
		want     Settings
		wantErr  bool
	}{
		{name: "no settings key", want: inherited},
		{name: "null settings", settings: "    settings:\n", want: inherited},
		{name: "empty settings", settings: "    settings: {}\n", want: inherited},
		{name: "unreadable value", settings: "    settings: {transfers: abc}\n", wantErr: true},
		{name: "some keys set", settings: "    settings: {trash_retention_days: 7, excludes: [\"*.tmp\"]}\n", want: partial},
		{name: "explicit zero values", settings: "    settings: {trash_retention_days: 0, max_delete_percent: 0, transfers: 0, mirror_config: false, bandwidth_limit: \"\", excludes: []}\n", want: zeroed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, err := Parse([]byte(base + tt.settings))
			if tt.wantErr {
				if err == nil || !strings.Contains(err.Error(), `stream "Photos"`) {
					t.Fatalf("want an error naming the stream, got %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := c.Streams[0].Settings; !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("got %+v\nwant %+v", got, tt.want)
			}
		})
	}
}

func TestStreamSettingsDoNotShareDefaultExcludes(t *testing.T) {
	c, err := Parse([]byte(`targets:
  - {id: t, name: ssd, kind: local, spec: /b}
streams:
  - {id: a, name: Photos, source: {spec: /a}, targets: [t]}
`))
	if err != nil {
		t.Fatal(err)
	}
	c.Streams[0].Settings.Excludes[0] = "changed"
	if got := c.Defaults.Excludes[0]; got != ".DS_Store" {
		t.Fatalf("editing a stream changed the defaults: %q", got)
	}
}

// A zero value the user chose must not turn back into the default on reload.
func TestSavedZeroSettingsSurviveReload(t *testing.T) {
	c := New()
	c.Defaults.Fill, c.Defaults.BandwidthLimit = true, "5M"
	c.Defaults.NotifyCommand, c.Defaults.Schedule = "true", "0 3 * * *"
	c.Streams = []Stream{{ID: "a", Name: "Photos", Source: Endpoint{Spec: "/a"},
		Targets: []Target{{ID: "t", Name: "ssd", Endpoint: Endpoint{Spec: "/b"}}}}}
	p := filepath.Join(t.TempDir(), "c.yaml")
	if err := c.Save(p); err != nil {
		t.Fatal(err)
	}
	got, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	want := Settings{Excludes: []string{}}
	if s := got.Streams[0].Settings; !reflect.DeepEqual(s, want) {
		t.Fatalf("got %+v\nwant %+v", s, want)
	}
}

func TestMarshalLeavesConfigUnchanged(t *testing.T) {
	registered := Target{ID: "t", Name: "new name", Endpoint: Endpoint{Kind: "local", Spec: "/b"}}
	stale := Target{ID: "t", Name: "old name", Endpoint: registered.Endpoint}
	unregistered := Target{ID: "u", Name: "extra", Endpoint: Endpoint{Kind: "local", Spec: "/c"}}
	c := New()
	c.Targets = []Target{registered}
	c.Streams = []Stream{{ID: "a", Name: "P", Source: Endpoint{Spec: "/a"}, Targets: []Target{stale, unregistered}}}

	b, err := c.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if want := []Target{registered}; !slices.Equal(c.Targets, want) {
		t.Errorf("registry changed: %+v", c.Targets)
	}
	if want := []Target{stale, unregistered}; !slices.Equal(c.Streams[0].Targets, want) {
		t.Errorf("stream targets changed: %+v", c.Streams[0].Targets)
	}
	out, err := Parse(b)
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Targets) != 2 {
		t.Errorf("output lacks the stream's unregistered target: %+v", out.Targets)
	}
}

func TestSaveRefusesToRevertChangesMadeSinceLoad(t *testing.T) {
	target := Target{ID: "t", Name: "ssd", Endpoint: Endpoint{Kind: "local", Spec: "/b"}}
	other := Target{ID: "o", Name: "nas", Endpoint: Endpoint{Kind: "local", Spec: "/c"}}
	save := func(t *testing.T, c *Config, p string) {
		t.Helper()
		if err := c.Save(p); err != nil {
			t.Fatal(err)
		}
	}
	tests := []struct {
		name    string
		exists  bool // a config file is there when it is loaded
		change  func(t *testing.T, p string)
		wantErr string
	}{
		{name: "untouched file", exists: true, change: func(*testing.T, string) {}},
		{name: "still no file", change: func(*testing.T, string) {}},
		{name: "another process saved", exists: true, wantErr: "changed on disk",
			change: func(t *testing.T, p string) {
				c, err := Load(p)
				if err != nil {
					t.Fatal(err)
				}
				c.Targets = append(c.Targets, other)
				save(t, c, p)
			}},
		{name: "another process created the file", wantErr: "changed on disk",
			change: func(t *testing.T, p string) {
				c := New()
				c.Targets = []Target{other}
				save(t, c, p)
			}},
		{name: "file removed", exists: true, wantErr: "changed on disk",
			change: func(t *testing.T, p string) {
				if err := os.Remove(p); err != nil {
					t.Fatal(err)
				}
			}},
		{name: "lock cannot be taken", exists: true, wantErr: ".lock",
			change: func(t *testing.T, p string) {
				if err := os.RemoveAll(p + ".lock"); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(p+".lock", 0o700); err != nil {
					t.Fatal(err)
				}
			}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "c.yaml")
			if tt.exists {
				save(t, New(), p)
			}
			c, err := Load(p)
			if err != nil {
				t.Fatal(err)
			}
			tt.change(t, p)
			before, _ := os.ReadFile(p) // nil when there is no file
			c.Targets = append(c.Targets, target)
			err = c.Save(p)
			if tt.wantErr == "" {
				if err != nil {
					t.Fatal(err)
				}
				c.Targets[0].Name = "renamed"
				save(t, c, p) // its own earlier save is not a foreign change
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("Save = %v, want an error containing %q", err, tt.wantErr)
			}
			if after, _ := os.ReadFile(p); !bytes.Equal(after, before) {
				t.Fatalf("refused save changed the file:\n%s", after)
			}
		})
	}
}
