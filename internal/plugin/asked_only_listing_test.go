package plugin

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// 🙌DPRK🙌 on Discord: Google banned an Antigravity account that had only
// been added in magpie. A provider that acts only when asked
// (ListingAskedOnly) is asked its models on a sign-in to it and on the
// user's fetch (ProvidersAsking), never by a listing magpie begins itself:
// the hourly one, a start's, one after a plugin changed. Each account's own
// list is the one it told last meanwhile.
func TestAskedOnlyListedWhenAsked(t *testing.T) {
	sandbox(t)
	var hits atomic.Int32
	var name atomic.Value
	name.Store("extra")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		fmt.Fprint(w, name.Load())
	}))
	defer srv.Close()
	t.Setenv("FAKE_MODELS", srv.URL+"/models")
	wasOff, wasAsked := ListingOff, ListingAskedOnly
	t.Cleanup(func() { ListingOff, ListingAskedOnly = wasOff, wasAsked })
	ListingOff = nil
	ListingAskedOnly = func() []string { return []string{"fakeco"} }
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	abs, _ := filepath.Abs("testdata/fake/index.js")
	if _, err := Add(ctx, abs); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"k1", "k2"} {
		if _, err := APIKey(ctx, "fakeco", 0, nil, k, NewAccount); err != nil {
			t.Fatal(err)
		}
	}
	has := func(ps []Provider, id string) bool {
		t.Helper()
		if len(ps) != 1 {
			t.Fatalf("Providers = %+v", ps)
		}
		return slices.ContainsFunc(ps[0].Models, func(m Model) bool { return m.ID == id })
	}
	second := func(ps []Provider) []string {
		t.Helper()
		if len(ps) != 1 || len(ps[0].Accounts) != 2 {
			t.Fatalf("Providers = %+v", ps)
		}
		return ps[0].Accounts[1].Models
	}

	// signed in just now: asked
	ps, err := Providers(ctx)
	if err != nil || !has(ps, "fake-extra") || hits.Load() == 0 {
		t.Fatalf("signed in, Providers = %+v, %v (hits %d)", ps, err, hits.Load())
	}
	if !slices.Contains(second(ps), "fake-extra") {
		t.Fatalf("signed in, the second account's list = %v", second(ps))
	}

	// magpie's own listing, as the hourly one: asked nothing, each list
	// as told last
	name.Store("newer")
	before := hits.Load()
	ps, err = Providers(ctx)
	if n := hits.Load() - before; n != 0 {
		t.Fatalf("magpie's own listing asked the vendor %d times", n)
	}
	if err != nil || !has(ps, "fake-extra") || has(ps, "fake-newer") || ps[0].FellBack {
		t.Fatalf("magpie's own listing, the list told last went: %+v, %v", ps, err)
	}
	if l := second(ps); !slices.Contains(l, "fake-extra") {
		t.Fatalf("magpie's own listing, the second account's own list went: %v", l)
	}

	// the user's fetch: asked
	if ps, err = ProvidersAsking(ctx, "fakeco"); err != nil || !has(ps, "fake-newer") || hits.Load() == before {
		t.Fatalf("the user's fetch, ProvidersAsking = %+v, %v (hits %d)", ps, err, hits.Load())
	}

	// a magpie started again lists in the background (Cached): asked
	// nothing, the list kept on disk shown
	name.Store("started")
	before = hits.Load()
	startAgain := func() {
		provMu.Lock()
		provCache, provGood, provTried, provScope = nil, false, false, listScope{}
		provMu.Unlock()
		Cached()
		Refreshed()
		provMu.Lock()
		good := provGood
		provMu.Unlock()
		if !good {
			t.Fatal("no listing was kept after a start: the test asks nothing")
		}
	}
	startAgain()
	if n := hits.Load() - before; n != 0 {
		t.Fatalf("a start asked the vendor %d times", n)
	}
	if ps := Cached(); !has(ps, "fake-newer") || has(ps, "fake-started") || !slices.Contains(second(ps), "fake-newer") {
		t.Fatalf("after a start, Cached = %+v", ps)
	}

	// none kept on disk either: the catalog's models, still asked nothing
	if err := os.Remove(providersPath()); err != nil {
		t.Fatal(err)
	}
	startAgain()
	if n := hits.Load() - before; n != 0 {
		t.Fatalf("a start with no list kept asked the vendor %d times", n)
	}
	if ps := Cached(); !has(ps, "fake-1") || has(ps, "fake-started") {
		t.Fatalf("after a start with no list kept, Cached = %+v", ps)
	}

	// another account signed in to: asked, once
	if _, err := APIKey(ctx, "fakeco", 0, nil, "k3", NewAccount); err != nil {
		t.Fatal(err)
	}
	if _, err = Providers(ctx); err != nil || hits.Load() == before {
		t.Fatalf("a sign-in, the vendor wasn't asked: %v", err)
	}
	before = hits.Load()
	if _, err = Providers(ctx); err != nil || hits.Load() != before {
		t.Fatalf("the listing after the sign-in's asked again: %v (hits %d, was %d)", err, hits.Load(), before)
	}
}

// A plugin installed, updated or switched has its own providers listed
// again, and every other plugin's keep the lists they told: each update of
// any plugin asked every vendor for its models, Antigravity's too.
func TestRestartForListsTheChangedPlugin(t *testing.T) {
	sandbox(t)
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		fmt.Fprint(w, "extra")
	}))
	defer srv.Close()
	t.Setenv("FAKE_MODELS", srv.URL+"/models")
	logf := filepath.Join(t.TempDir(), "logco.log")
	t.Setenv("LOGCO_LOG", logf)
	wasOff, wasAsked := ListingOff, ListingAskedOnly
	t.Cleanup(func() { ListingOff, ListingAskedOnly = wasOff, wasAsked })
	ListingOff, ListingAskedOnly = nil, nil
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "package.json"), []byte(`{"name":"opencode-logco-auth","version":"1.0.0","type":"module","main":"index.js"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "index.js"), []byte(`import { appendFileSync } from "node:fs"
export const Logco = async () => ({
  config: async (cfg) => {
    cfg.provider ??= {}
    cfg.provider.logco ??= { name: "Logco", npm: "@ai-sdk/openai-compatible", api: "http://127.0.0.1:9/v1", models: { "log-1": { name: "Log 1" } } }
  },
  provider: { id: "logco", async models(p) { appendFileSync(process.env.LOGCO_LOG, "asked\n"); return p.models } },
  auth: { provider: "logco", methods: [{ type: "api", label: "API key" }] },
})
`), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	fake, _ := filepath.Abs("testdata/fake/index.js")
	if _, err := Add(ctx, fake); err != nil {
		t.Fatal(err)
	}
	logco := filepath.Join(dir, "index.js")
	if _, err := Add(ctx, logco); err != nil {
		t.Fatal(err)
	}
	if _, err := APIKey(ctx, "fakeco", 0, nil, "k1", NewAccount); err != nil {
		t.Fatal(err)
	}
	if _, err := APIKey(ctx, "logco", 0, nil, "l1", NewAccount); err != nil {
		t.Fatal(err)
	}
	asked := func() int {
		b, _ := os.ReadFile(logf)
		return strings.Count(string(b), "asked")
	}
	listed := func() []Provider {
		t.Helper()
		Cached()
		Refreshed()
		return Cached()
	}
	ps := listed()
	if hits.Load() == 0 || asked() == 0 || len(ps) != 2 {
		t.Fatalf("each plugin listed: fakeco %d, logco %d, %+v", hits.Load(), asked(), ps)
	}

	// logco added again, as an update installs it: logco alone is asked
	h, l := hits.Load(), asked()
	if _, err := Add(ctx, logco); err != nil {
		t.Fatal(err)
	}
	ps = listed()
	if asked() == l {
		t.Fatal("logco, added again, wasn't listed: the test asks nothing")
	}
	if n := hits.Load() - h; n != 0 {
		t.Fatalf("logco added again, fakeco was asked %d times", n)
	}
	i := slices.IndexFunc(ps, func(p Provider) bool { return p.ID == "fakeco" })
	if i < 0 || !slices.ContainsFunc(ps[i].Models, func(m Model) bool { return m.ID == "fake-extra" }) || ps[i].FellBack {
		t.Fatalf("logco added again, fakeco's list went: %+v", ps)
	}

	// every plugin changed (Restart, as a Bun update): every one is asked
	h = hits.Load()
	Restart()
	listed()
	if hits.Load() == h {
		t.Fatal("Restart listed fakeco no more")
	}
}

// The agy-cli, agy-tui and antigravity plugins keep each account's list
// and ask their vendor again only at a sign-in, with no list kept, or
// when their models hook is told refresh: true. The user's refresh tells
// the providers it asks (UserRefresh with ProvidersAsking), and nothing
// else does: a listing magpie begins itself, a fetch that isn't the
// user's, or the other providers in the user's listing.
func TestUserRefreshTellsTheModelsHook(t *testing.T) {
	sandbox(t)
	var told, plain atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("refresh") == "1" {
			told.Add(1)
		} else {
			plain.Add(1)
		}
		fmt.Fprint(w, "extra")
	}))
	defer srv.Close()
	t.Setenv("FAKE_MODELS", srv.URL+"/models")
	wasOff, wasAsked := ListingOff, ListingAskedOnly
	t.Cleanup(func() { ListingOff, ListingAskedOnly = wasOff, wasAsked })
	ListingOff, ListingAskedOnly = nil, nil
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	abs, _ := filepath.Abs("testdata/fake/index.js")
	if _, err := Add(ctx, abs); err != nil {
		t.Fatal(err)
	}
	if _, err := APIKey(ctx, "fakeco", 0, nil, "k1", NewAccount); err != nil {
		t.Fatal(err)
	}
	step := func(what string, list func() error, wantTold bool) {
		t.Helper()
		t0, p0 := told.Load(), plain.Load()
		if err := list(); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		if got := told.Load() - t0; (got > 0) != wantTold {
			t.Fatalf("%s: the hook was told refresh %d times (asked plainly %d)", what, got, plain.Load()-p0)
		}
		if told.Load()-t0+plain.Load()-p0 == 0 {
			t.Fatalf("%s: the hook asked nothing, so the test proves nothing", what)
		}
	}
	listing := func(c context.Context, ids ...string) func() error {
		return func() error { _, err := ProvidersAsking(c, ids...); return err }
	}
	step("magpie's own listing", listing(ctx), false)
	step("a fetch that isn't the user's", listing(ctx, "fakeco"), false)
	step("a listing with the user's mark asking no provider", listing(UserRefresh(ctx)), false)
	step("the user's refresh", listing(UserRefresh(ctx), "fakeco"), true)
	step("magpie's own listing after it", listing(ctx), false)
}

// Updating a ListingAskedOnly plugin that opts in via provider.localModels === true
// triggers one offline/local metadata relist so new capabilities (such as pdf)
// take effect immediately without passing refresh: true or contacting the
// vendor, across all signed-in accounts, and subsequent listings stay quiet
// until the plugin updates again.
func TestAskedOnlyLocalRelistOnPluginUpdate(t *testing.T) {
	sandbox(t)
	logf := filepath.Join(t.TempDir(), "localco.log")
	t.Setenv("LOCALCO_LOG", logf)
	wasOff, wasAsked := ListingOff, ListingAskedOnly
	t.Cleanup(func() { ListingOff, ListingAskedOnly = wasOff, wasAsked })
	ListingOff = nil
	ListingAskedOnly = func() []string { return []string{"localco"} }

	dir := t.TempDir()
	writePlugin := func(ver string, pdf bool) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, "package.json"), []byte(fmt.Sprintf(`{"name":"opencode-localco-auth","version":%q,"type":"module","main":"index.js"}`, ver)), 0o644); err != nil {
			t.Fatal(err)
		}
		src := fmt.Sprintf(`import { appendFileSync } from "node:fs"
export const Localco = async () => ({
  config: async (cfg) => {
    cfg.provider ??= {}
    cfg.provider.localco ??= { name: "Localco", npm: "@ai-sdk/openai-compatible", api: "http://127.0.0.1:9/v1" }
  },
  provider: {
    id: "localco",
    localModels: true,
    async models(_given, ctx) {
      appendFileSync(process.env.LOCALCO_LOG, JSON.stringify({ key: ctx?.auth?.key, refresh: !!ctx?.refresh, local: !!ctx?.local }) + "\n")
      return {
        "gemini-4-carbon": {
          id: "gemini-4-carbon",
          name: "Gemini 4 Carbon",
          capabilities: {
            attachment: true,
            input: { text: true, image: true, video: true, audio: false, pdf: %t },
            output: { text: true },
          },
        },
      }
    },
  },
  auth: { provider: "localco", methods: [{ type: "api", label: "API key" }] },
})
`, pdf)
		if err := os.WriteFile(filepath.Join(dir, "index.js"), []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	readCalls := func() []string {
		b, _ := os.ReadFile(logf)
		s := strings.TrimSpace(string(b))
		if s == "" {
			return nil
		}
		return strings.Split(s, "\n")
	}

	writePlugin("0.1.83", false)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	entry := filepath.Join(dir, "index.js")
	if _, err := Add(ctx, entry); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"k1", "k2"} {
		if _, err := APIKey(ctx, "localco", 0, nil, k, NewAccount); err != nil {
			t.Fatal(err)
		}
	}
	ps, err := Providers(ctx)
	if err != nil || len(ps) != 1 || len(ps[0].Models) != 1 {
		t.Fatalf("initial Providers = %+v, %v", ps, err)
	}
	if slices.Contains(ps[0].Models[0].Inputs, "pdf") {
		t.Fatalf("0.1.83 should not advertise pdf: %+v", ps[0].Models[0].Inputs)
	}
	if ps[0].PluginVersion != "0.1.83" {
		t.Fatalf("initial PluginVersion = %q, want 0.1.83", ps[0].PluginVersion)
	}

	// Regular magpie listing with unchanged version: quiet, hook not called.
	n0 := len(readCalls())
	if _, err := Providers(ctx); err != nil {
		t.Fatal(err)
	}
	if len(readCalls()) != n0 {
		t.Fatalf("unchanged ListingAskedOnly plugin was called again: %v", readCalls())
	}

	// Update plugin 0.1.83 -> 0.1.86 (adds pdf: true) and restart for this plugin.
	writePlugin("0.1.86", true)
	RestartFor(entry)
	Cached()
	Refreshed()

	got := Cached()
	if len(got) != 1 || len(got[0].Models) != 1 || !slices.Contains(got[0].Models[0].Inputs, "pdf") {
		t.Fatalf("after 0.1.83 -> 0.1.86 update, Cached = %+v, want pdf in inputs", got)
	}
	if got[0].PluginVersion != "0.1.86" {
		t.Fatalf("after update, PluginVersion = %q, want 0.1.86", got[0].PluginVersion)
	}
	calls := readCalls()
	if len(calls) != n0+2 {
		t.Fatalf("update relist calls = %v, want 2 calls (one per account)", calls)
	}
	for _, line := range calls[n0:] {
		if !strings.Contains(line, `"refresh":false`) || !strings.Contains(line, `"local":true`) {
			t.Fatalf("update relist call = %s, want refresh=false local=true", line)
		}
	}

	// Next listing after version recorded: quiet again.
	n1 := len(calls)
	if _, err := Providers(ctx); err != nil {
		t.Fatal(err)
	}
	if len(readCalls()) != n1 {
		t.Fatalf("subsequent listing after 0.1.86 called hook again: %v", readCalls())
	}

	// Simulate a cold start from an older plugin-providers.json on disk with
	// empty PluginVersion and stale capabilities (missing pdf): an opted-in
	// localModels plugin runs one offline relist, recovers pdf, and stays quiet
	// on subsequent listings.
	stale := []Provider{{
		ID:   "localco",
		Spec: entry,
		Name: "Localco",
		Models: []Model{{
			ID:         "gemini-4-carbon",
			Name:       "Gemini 4 Carbon",
			Inputs:     []string{"text", "image", "video"},
			InputsSaid: true,
		}},
	}}
	sb, _ := json.Marshal(stale)
	if err := os.WriteFile(providersPath(), sb, 0o600); err != nil {
		t.Fatal(err)
	}
	provMu.Lock()
	provCache, provGood, provTried, provScope = nil, false, false, listScope{}
	provMu.Unlock()
	if _, err := Providers(ctx); err != nil {
		t.Fatal(err)
	}
	afterCold := Cached()
	if len(afterCold) != 1 || !slices.Contains(afterCold[0].Models[0].Inputs, "pdf") || afterCold[0].PluginVersion != "0.1.86" {
		t.Fatalf("after cold start from empty PluginVersion, Cached = %+v, want pdf and PluginVersion 0.1.86", afterCold)
	}
	n2 := len(readCalls())
	if n2 != n1+2 {
		t.Fatalf("cold start from empty PluginVersion calls = %d, want %d", n2, n1+2)
	}
	if _, err := Providers(ctx); err != nil {
		t.Fatal(err)
	}
	if len(readCalls()) != n2 {
		t.Fatalf("listing after cold-start baseline called hook again: %v", readCalls())
	}

	// When the provider is switched off (ListingOff), even a version bump stays quiet.
	ListingOff = func() []string { return []string{"localco"} }
	writePlugin("0.1.87", false)
	RestartFor(entry)
	Cached()
	Refreshed()
	if len(readCalls()) != n2 {
		t.Fatalf("switched-off ListingAskedOnly plugin was called on update: %v", readCalls())
	}
}

// A ListingAskedOnly plugin that does NOT opt in with provider.localModels === true
// is never invoked during a post-update relist (protecting subprocess-based
// hooks from running vendor CLIs on update).
func TestAskedOnlyWithoutLocalModelsStaysQuietOnPluginUpdate(t *testing.T) {
	sandbox(t)
	logf := filepath.Join(t.TempDir(), "quietco.log")
	t.Setenv("QUIETCO_LOG", logf)
	wasOff, wasAsked := ListingOff, ListingAskedOnly
	t.Cleanup(func() { ListingOff, ListingAskedOnly = wasOff, wasAsked })
	ListingOff = nil
	ListingAskedOnly = func() []string { return []string{"quietco"} }

	dir := t.TempDir()
	writePkg := func(ver string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, "package.json"), []byte(fmt.Sprintf(`{"name":"opencode-quietco-auth","version":%q,"type":"module","main":"index.js"}`, ver)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writePkg("1.0.0")
	if err := os.WriteFile(filepath.Join(dir, "index.js"), []byte(`import { appendFileSync } from "node:fs"
export const Quietco = async () => ({
  config: async (cfg) => {
    cfg.provider ??= {}
    cfg.provider.quietco ??= { name: "Quietco", npm: "@ai-sdk/openai-compatible", api: "http://127.0.0.1:9/v1" }
  },
  provider: {
    id: "quietco",
    async models() {
      appendFileSync(process.env.QUIETCO_LOG, "called\n")
      return { "q-1": { id: "q-1", name: "Q 1" } }
    },
  },
  auth: { provider: "quietco", methods: [{ type: "api", label: "API key" }] },
})
`), 0o644); err != nil {
		t.Fatal(err)
	}
	count := func() int {
		b, _ := os.ReadFile(logf)
		return strings.Count(string(b), "called")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	entry := filepath.Join(dir, "index.js")
	if _, err := Add(ctx, entry); err != nil {
		t.Fatal(err)
	}
	if _, err := APIKey(ctx, "quietco", 0, nil, "k1", NewAccount); err != nil {
		t.Fatal(err)
	}
	if ps, err := Providers(ctx); err != nil || len(ps) != 1 || ps[0].PluginVersion != "1.0.0" {
		t.Fatalf("initial sign-in Providers = %+v, %v", ps, err)
	}
	before := count()

	// Bump version: without localModels: true, the models hook must NOT run.
	writePkg("1.1.0")
	RestartFor(entry)
	Cached()
	Refreshed()

	if n := count() - before; n != 0 {
		t.Fatalf("non-opt-in ListingAskedOnly plugin was called %d times on update, want 0", n)
	}
	got := Cached()
	if len(got) != 1 || got[0].FellBack || got[0].PluginVersion != "1.1.0" || !slices.ContainsFunc(got[0].Models, func(m Model) bool { return m.ID == "q-1" }) {
		t.Fatalf("after update, Cached = %+v, want q-1 preserved and PluginVersion 1.1.0", got)
	}

	// Cold start from an older disk plugin-providers.json with empty PluginVersion:
	// non-opt-in plugin must still NOT be called and quietly records baseline 1.1.0.
	stale := []Provider{{
		ID:     "quietco",
		Spec:   entry,
		Name:   "Quietco",
		Models: []Model{{ID: "q-1", Name: "Q 1"}},
	}}
	sb, _ := json.Marshal(stale)
	if err := os.WriteFile(providersPath(), sb, 0o600); err != nil {
		t.Fatal(err)
	}
	provMu.Lock()
	provCache, provGood, provTried, provScope = nil, false, false, listScope{}
	provMu.Unlock()
	if _, err := Providers(ctx); err != nil {
		t.Fatal(err)
	}
	if n := count() - before; n != 0 {
		t.Fatalf("cold start with empty PluginVersion called non-opt-in plugin %d times, want 0", n)
	}
	if after := Cached(); len(after) != 1 || after[0].PluginVersion != "1.1.0" {
		t.Fatalf("after cold start baseline, Cached = %+v, want PluginVersion 1.1.0", after)
	}
}

// Even if an opted-in localModels plugin mistakenly calls fetch() during a
// post-update local relist, the host blocks the fetch before any network
// request goes out, preserves the last good list without error, and records
// the new version so it is not retried.
func TestAskedOnlyLocalRelistBlocksNetworkOnPluginUpdate(t *testing.T) {
	sandbox(t)
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		fmt.Fprint(w, "extra")
	}))
	defer srv.Close()
	t.Setenv("NETCO_URL", srv.URL+"/models")
	wasOff, wasAsked := ListingOff, ListingAskedOnly
	t.Cleanup(func() { ListingOff, ListingAskedOnly = wasOff, wasAsked })
	ListingOff = nil
	ListingAskedOnly = func() []string { return []string{"netco"} }

	dir := t.TempDir()
	writePkg := func(ver string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, "package.json"), []byte(fmt.Sprintf(`{"name":"opencode-netco-auth","version":%q,"type":"module","main":"index.js"}`, ver)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writePkg("1.0.0")
	if err := os.WriteFile(filepath.Join(dir, "index.js"), []byte(`export const Netco = async () => ({
  config: async (cfg) => {
    cfg.provider ??= {}
    cfg.provider.netco ??= { name: "Netco", npm: "@ai-sdk/openai-compatible", api: "http://127.0.0.1:9/v1", models: { "net-default": { name: "Net Default" } } }
  },
  provider: {
    id: "netco",
    localModels: true,
    async models() {
      const r = await fetch(process.env.NETCO_URL)
      const name = (await r.text()).trim()
      return { ["net-" + name]: { id: "net-" + name, name: "Net " + name } }
    },
  },
  auth: { provider: "netco", methods: [{ type: "api", label: "API key" }] },
})
`), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	entry := filepath.Join(dir, "index.js")
	if _, err := Add(ctx, entry); err != nil {
		t.Fatal(err)
	}
	if _, err := APIKey(ctx, "netco", 0, nil, "k1", NewAccount); err != nil {
		t.Fatal(err)
	}
	ps, err := Providers(ctx)
	if err != nil || len(ps) != 1 || !slices.ContainsFunc(ps[0].Models, func(m Model) bool { return m.ID == "net-extra" }) {
		t.Fatalf("initial sign-in Providers = %+v, %v", ps, err)
	}

	// Bump plugin version: offline relist must block fetch (0 vendor hits),
	// keep net-extra without FellBack/ListError, and stamp PluginVersion 1.1.0.
	before := hits.Load()
	writePkg("1.1.0")
	RestartFor(entry)
	Cached()
	Refreshed()

	if n := hits.Load() - before; n != 0 {
		t.Fatalf("offline relist hit the vendor %d times, want 0", n)
	}
	got := Cached()
	if len(got) != 1 || got[0].FellBack || got[0].ListError != "" || !slices.ContainsFunc(got[0].Models, func(m Model) bool { return m.ID == "net-extra" }) {
		t.Fatalf("after blocked offline relist, Cached = %+v, want net-extra preserved cleanly", got)
	}
	if got[0].PluginVersion != "1.1.0" {
		t.Fatalf("PluginVersion = %q, want 1.1.0", got[0].PluginVersion)
	}

	// Subsequent listing must also make 0 hits.
	if _, err := Providers(ctx); err != nil {
		t.Fatal(err)
	}
	if n := hits.Load() - before; n != 0 {
		t.Fatalf("subsequent listing hit the vendor %d times, want 0", n)
	}
}
