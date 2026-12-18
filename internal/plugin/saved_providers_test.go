package plugin

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yetone/magpie/internal/settings"
)

// While the host hasn't listed the providers (offline, or a plugin that
// fails), Cached reads plugin-providers.json once for each version of the
// file: it read and decoded the whole file on every call, a few hundred KB
// for each look at a plugin's model from the window's drift poll.
func TestCachedReadsSavedProvidersOnce(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("USERPROFILE", dir)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(dir, "config"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(dir, "cache"))
	if err := os.MkdirAll(settings.Dir(), 0o700); err != nil {
		t.Fatal(err)
	}
	l, _ := json.Marshal(List{Plugins: []Entry{{Spec: "one"}}})
	if err := os.WriteFile(listPath(), l, 0o600); err != nil {
		t.Fatal(err)
	}
	var ps []Provider
	for i := range 300 {
		spec := "other"
		if i == 7 {
			spec = "one"
		}
		ps = append(ps, Provider{ID: fmt.Sprintf("p%d", i), Spec: spec, Name: fmt.Sprintf("P %d", i),
			Methods: []Method{{Type: "oauth", Label: "Sign in"}}, Models: []Model{{ID: "m1", Name: "M one"}, {ID: "m2", Name: "M two"}}})
	}
	b, _ := json.Marshal(ps)
	if err := os.WriteFile(providersPath(), b, 0o600); err != nil {
		t.Fatal(err)
	}
	provMu.Lock()
	was := [4]any{provCache, provGood, provTried, provBusy}
	provCache, provGood, provTried = nil, false, true // no refresh starts
	provMu.Unlock()
	t.Cleanup(func() {
		provMu.Lock()
		provCache, provGood, provTried, provBusy = was[0].([]Provider), was[1].(bool), was[2].(bool), was[3].(bool)
		provMu.Unlock()
	})

	got := Cached()
	if len(got) != 1 || got[0].ID != "p7" || len(got[0].Models) != 2 {
		t.Fatalf("Cached = %+v, want p7 from the saved file", got)
	}
	got[0].Name = "changed"
	if again := Cached(); again[0].Name != "P 7" {
		t.Fatalf("a change to what Cached gave reached the next: %q", again[0].Name)
	}
	// 300 providers decoded is thousands; one provider given is a few
	n := testing.AllocsPerRun(20, func() { Cached() })
	for range 4 {
		n = min(n, testing.AllocsPerRun(20, func() { Cached() }))
	}
	if n > 100 {
		t.Fatalf("Cached of a 300-provider saved file made %v allocations, want at most 100", n)
	}

	// a new version of the file is read
	ps[7].Name = "P seven"
	b, _ = json.Marshal(ps)
	if err := os.WriteFile(providersPath(), b, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := Cached(); len(got) != 1 || got[0].Name != "P seven" {
		t.Fatalf("after the file changed Cached = %+v, want the new name", got)
	}
}

// When another magpie process (e.g. `magpie provider refresh <id>` in a
// separate CLI process) writes a newer plugin-providers.json while this
// process already has provCache populated, Cached, CachedBySpec and Listed
// reload the updated model capabilities from disk without restarting.
func TestCachedReloadsWhenProvidersFileUpdatedExternally(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("USERPROFILE", dir)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(dir, "config"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(dir, "cache"))
	if err := os.MkdirAll(settings.Dir(), 0o700); err != nil {
		t.Fatal(err)
	}
	l, _ := json.Marshal(List{Plugins: []Entry{{Spec: "agy-tui-spec"}}})
	if err := os.WriteFile(listPath(), l, 0o600); err != nil {
		t.Fatal(err)
	}
	initial := []Provider{{
		ID:            "agy-tui",
		Spec:          "agy-tui-spec",
		Name:          "Antigravity (agy TUI)",
		PluginVersion: "0.1.83",
		Models: []Model{{
			ID:         "gemini-4-carbon",
			Name:       "Gemini 4 Carbon",
			Inputs:     []string{"text", "image", "video"},
			InputsSaid: true,
		}},
	}}
	b, _ := json.Marshal(initial)
	if err := os.WriteFile(providersPath(), b, 0o600); err != nil {
		t.Fatal(err)
	}
	oldTime := time.Now().Add(-10 * time.Second)
	if err := os.Chtimes(providersPath(), oldTime, oldTime); err != nil {
		t.Fatal(err)
	}

	provMu.Lock()
	was := [5]any{provCache, provGood, provTried, provBusy, provKeptAt}
	provCache, provGood, provTried, provKeptAt = initial, true, true, oldTime
	provMu.Unlock()
	seeList(true)
	var listedCalls atomic.Int32
	onListedMu.Lock()
	wasOnListed := onListed
	onListed = []func(){func() { listedCalls.Add(1) }}
	onListedMu.Unlock()
	t.Cleanup(func() {
		Told()
		onListedMu.Lock()
		onListed = wasOnListed
		onListedMu.Unlock()
		provMu.Lock()
		provCache, provGood, provTried, provBusy, provKeptAt = was[0].([]Provider), was[1].(bool), was[2].(bool), was[3].(bool), was[4].(time.Time)
		provMu.Unlock()
		seeList(false)
	})

	if got := Cached(); len(got) != 1 || slices.Contains(got[0].Models[0].Inputs, "pdf") {
		t.Fatalf("initial Cached = %+v, want inputs without pdf", got)
	}

	// Simulate an external `magpie provider refresh agy-tui` writing a newer
	// plugin-providers.json that includes "pdf" in inputs and preserves disk PluginVersion.
	updated := []Provider{{
		ID:            "agy-tui",
		Spec:          "agy-tui-spec",
		Name:          "Antigravity (agy TUI)",
		PluginVersion: "0.1.86",
		Models: []Model{{
			ID:         "gemini-4-carbon",
			Name:       "Gemini 4 Carbon",
			Inputs:     []string{"text", "image", "video", "pdf"},
			InputsSaid: true,
		}},
	}}
	ub, _ := json.Marshal(updated)
	if err := os.WriteFile(providersPath(), ub, 0o600); err != nil {
		t.Fatal(err)
	}
	newTime := time.Now().Add(2 * time.Second)
	if err := os.Chtimes(providersPath(), newTime, newTime); err != nil {
		t.Fatal(err)
	}

	got := Cached()
	Told()
	if len(got) != 1 || !slices.Contains(got[0].Models[0].Inputs, "pdf") || got[0].PluginVersion != "0.1.86" {
		t.Fatalf("after external write, Cached = %+v, want inputs including pdf and PluginVersion 0.1.86", got)
	}
	if n := listedCalls.Load(); n != 1 {
		t.Fatalf("after external write, OnListed fired %d times, want 1", n)
	}
	bySpec := CachedBySpec()
	if len(bySpec["agy-tui-spec"]) != 1 || !slices.Contains(bySpec["agy-tui-spec"][0].Models[0].Inputs, "pdf") {
		t.Fatalf("after external write, CachedBySpec = %+v, want inputs including pdf", bySpec)
	}
	listed, ok := Listed()
	if !ok || len(listed) != 1 || !slices.Contains(listed[0].Models[0].Inputs, "pdf") {
		t.Fatalf("after external write, Listed = %+v (%v), want inputs including pdf", listed, ok)
	}
	Told()
	if n := listedCalls.Load(); n != 1 {
		t.Fatalf("repeated reads without disk change fired OnListed again: %d", n)
	}
}
