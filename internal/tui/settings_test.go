package tui

import (
	"path/filepath"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/chriha/tines/internal/config"
	"github.com/chriha/tines/internal/runner"
)

var numberInputs = []struct {
	name, value string
	want        int
	ok          bool
}{
	{name: "number", value: "45", want: 45, ok: true},
	{name: "zero", value: "0", ok: true},
	{name: "surrounding space", value: " 45 ", want: 45, ok: true},
	{name: "empty", value: ""},
	{name: "not a number", value: "x"},
	{name: "negative", value: "-5"},
	{name: "trailing text", value: "30x"},
	{name: "trailing word", value: "30 days"},
	{name: "fraction", value: "1.5"},
}

// setField fills one text field and moves to the last one, where enter submits.
func setField(t *testing.T, f *form, key, value string) {
	t.Helper()
	f.cur = len(f.fields) - 1
	for _, fl := range f.fields {
		if fl.key == key {
			fl.in.SetValue(value)
			return
		}
	}
	t.Fatalf("no field %q", key)
}

func TestWizardValidatesNumberSettings(t *testing.T) {
	for _, key := range []string{"retention", "maxdel"} {
		for _, tc := range numberInputs {
			t.Run(key+"/"+tc.name, func(t *testing.T) {
				m := &model{env: &runner.Env{Cfg: config.New()}}
				w := &wizard{step: wzSettings, stream: config.Stream{Settings: config.DefaultSettings()}}
				m.wiz = w
				m.initSettings(w)
				setField(t, w.settings, key, tc.value)

				m.wizardKey(tea.KeyMsg{Type: tea.KeyEnter})

				got := w.stream.Settings.TrashRetentionDays
				if key == "maxdel" {
					got = w.stream.Settings.MaxDeletePercent
				}
				if !tc.ok {
					unchanged := config.DefaultSettings()
					if w.step != wzSettings || w.err == "" {
						t.Errorf("%q accepted: step %d, err %q", tc.value, w.step, w.err)
					}
					if w.stream.Settings.TrashRetentionDays != unchanged.TrashRetentionDays || w.stream.Settings.MaxDeletePercent != unchanged.MaxDeletePercent {
						t.Errorf("%q changed the settings: %+v", tc.value, w.stream.Settings)
					}
					return
				}
				if w.step != wzReview || got != tc.want {
					t.Errorf("%q: step %d, err %q, got %d, want %d", tc.value, w.step, w.err, got, tc.want)
				}
			})
		}
	}
}

func TestEditValidatesNumberSettings(t *testing.T) {
	for _, key := range []string{"retention", "maxdel", "transfers"} {
		for _, tc := range numberInputs {
			// an empty transfers field leaves the number of transfers to rclone
			ok := tc.ok || (key == "transfers" && tc.value == "")
			t.Run(key+"/"+tc.name, func(t *testing.T) {
				cfg := config.New()
				target := config.Target{ID: "t1", Name: "Disk", Endpoint: config.Endpoint{Kind: "local", Spec: "/nonexistent/target"}}
				cfg.Targets = []config.Target{target}
				cfg.Streams = []config.Stream{{ID: "s1", Name: "Photos", Source: config.Endpoint{Kind: "local", Spec: "/nonexistent/source"},
					Targets: []config.Target{target}, Settings: config.DefaultSettings()}}
				m := &model{env: &runner.Env{Cfg: cfg, CfgPath: filepath.Join(t.TempDir(), "c.yaml")}}
				m.openEdit(m.stream())
				setField(t, m.edit, key, tc.value)

				m.editKey(tea.KeyMsg{Type: tea.KeyEnter})

				s := m.stream().Settings
				got := map[string]int{"retention": s.TrashRetentionDays, "maxdel": s.MaxDeletePercent, "transfers": s.Transfers}[key]
				if !ok {
					def := config.DefaultSettings()
					want := map[string]int{"retention": def.TrashRetentionDays, "maxdel": def.MaxDeletePercent, "transfers": def.Transfers}[key]
					if m.screen != scEdit || got != want {
						t.Errorf("%q accepted: screen %d, saved %d", tc.value, m.screen, got)
					}
					return
				}
				if m.screen != scDash || got != tc.want {
					t.Errorf("%q: screen %d, msg %q, got %d, want %d", tc.value, m.screen, m.msg, got, tc.want)
				}
			})
		}
	}
}
