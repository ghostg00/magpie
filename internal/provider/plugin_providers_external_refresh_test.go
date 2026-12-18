package provider

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/yetone/magpie/internal/plugin"
	"github.com/yetone/magpie/internal/settings"
)

// When another magpie process (e.g. `magpie provider refresh agy-tui`) writes
// a newer plugin-providers.json with updated model capabilities (such as
// adding "pdf" to inputs), provider.Served() sees the change on the very next
// request without waiting for keptFor (1 minute) to expire.
func TestServedReloadsWhenPluginProvidersUpdatedExternally(t *testing.T) {
	isolate(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))
	t.Cleanup(func() { plugin.UseCached(nil) })

	defer func(d, k time.Duration) { heldFor, keptFor = d, k }(heldFor, keptFor)
	heldFor = time.Minute
	keptFor = time.Minute

	if err := os.MkdirAll(settings.Dir(), 0o700); err != nil {
		t.Fatal(err)
	}
	listJSON, _ := json.Marshal(plugin.List{Plugins: []plugin.Entry{{Spec: "agy-tui-spec"}}})
	if err := os.WriteFile(filepath.Join(settings.Dir(), "plugins.json"), listJSON, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(plugin.AuthPath(), []byte(`{"agy-tui":{"type":"api","key":"acct-1"}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	writeProviders := func(inputs []string, mod time.Time) []plugin.Provider {
		t.Helper()
		ps := []plugin.Provider{{
			ID:        "agy-tui",
			Spec:      "agy-tui-spec",
			Name:      "Antigravity (agy TUI)",
			SignedIn:  true,
			AuthType:  "api",
			AccountID: "u@example.com",
			Models: []plugin.Model{{
				ID:         "gemini-4-carbon",
				Name:       "Gemini 4 Carbon",
				NPM:        "@ai-sdk/openai-compatible",
				URL:        "agy-tui://local",
				APIID:      "gemini-4-carbon",
				Inputs:     inputs,
				InputsSaid: true,
			}},
		}}
		b, err := json.Marshal(ps)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(plugin.ProvidersPath(), b, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(plugin.ProvidersPath(), mod, mod); err != nil {
			t.Fatal(err)
		}
		return ps
	}

	initial := writeProviders([]string{"text", "image", "video"}, time.Now().Add(-10*time.Second))
	plugin.UseCached(initial)
	if err := Save(Provider{ID: "agy-tui", Name: "Antigravity (agy TUI)", Models: []string{"gemini-4-carbon"}}); err != nil {
		t.Fatal(err)
	}

	servedInputs := func() []string {
		t.Helper()
		defer Hold()()
		for _, e := range Served() {
			if e.Group == "" && e.Provider.ID == "agy-tui" && e.Model == "gemini-4-carbon" {
				return e.Inputs
			}
		}
		t.Fatal("agy-tui/gemini-4-carbon not found in Served()")
		return nil
	}

	if got := servedInputs(); slices.Contains(got, "pdf") {
		t.Fatalf("initial Served() inputs = %v, want no pdf", got)
	}

	// Simulate an external `magpie provider refresh agy-tui` writing a newer
	// plugin-providers.json while keptFor (1m) and heldFor (1m) are still warm.
	writeProviders([]string{"text", "image", "video", "pdf"}, time.Now().Add(2*time.Second))

	if got := servedInputs(); !slices.Contains(got, "pdf") {
		t.Fatalf("after external plugin-providers.json write, Served() inputs = %v, want pdf immediately", got)
	}
}
