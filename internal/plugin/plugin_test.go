package plugin

import (
	"net/http/httptest"
	"testing"
)

func TestResolveGroupStateOnlyExposesGroupOverride(t *testing.T) {
	manifest := Manifest{ID: "demo", DefaultEnabled: false}
	group := GroupInfo{ID: "123", Name: "demo", BotRole: "member"}
	global := map[string]Setting{
		"demo": {PluginID: "demo", ScopeType: ScopeGlobal, Enabled: true, Revision: 7},
	}

	state := resolveGroupState(manifest, group, 123, global, nil)
	if !state.Enabled || state.Source != ScopeGlobal {
		t.Fatalf("global state = %+v", state)
	}
	if state.Setting != nil {
		t.Fatalf("global setting must not be exposed as a group revision: %+v", state.Setting)
	}

	groupSettings := map[string]map[int64]Setting{
		"demo": {123: {PluginID: "demo", ScopeType: ScopeGroup, GroupID: int64Pointer(123), Enabled: false, Revision: 4}},
	}
	state = resolveGroupState(manifest, group, 123, global, groupSettings)
	if state.Enabled || state.Source != ScopeGroup || state.Setting == nil || state.Setting.Revision != 4 {
		t.Fatalf("group state = %+v setting=%+v", state, state.Setting)
	}
}

func TestPluginCommandConcurrencyLimit(t *testing.T) {
	runtime, err := NewRuntime(RuntimeOptions{Catalog: NewCatalog(""), Settings: &Service{}})
	if err != nil {
		t.Fatal(err)
	}
	if !runtime.TryAcquireCommand("demo") || !runtime.TryAcquireCommand("demo") {
		t.Fatal("first two plugin slots must be available")
	}
	if runtime.TryAcquireCommand("demo") {
		t.Fatal("third plugin slot must be rejected")
	}
	runtime.ReleaseCommand("demo")
	if !runtime.TryAcquireCommand("demo") {
		t.Fatal("released slot must be reusable")
	}
	runtime.ReleaseCommand("demo")
	runtime.ReleaseCommand("demo")
	runtime.ReleaseCommand("demo")
}

func TestManifestKeepsCommandTimeoutZero(t *testing.T) {
	manifest, err := ParseManifest([]byte(`id: demo
name: Demo
version: 0.1.0
commands:
  - name: /demo
    url: http://127.0.0.1:9000/command
`))
	if err != nil {
		t.Fatal(err)
	}
	if manifest.Commands[0].TimeoutMS != 0 {
		t.Fatalf("timeout = %d, want 0 so runtime can fall back to config", manifest.Commands[0].TimeoutMS)
	}
}

func TestGatewayPerPluginToken(t *testing.T) {
	gateway := &Gateway{
		tokens: map[string]string{"codex-reset": "token-codex"},
	}
	request := httptest.NewRequest("GET", "/v1/groups", nil)
	request.Header.Set("Authorization", "Bearer token-codex")
	recorder := httptest.NewRecorder()
	if id, ok := gateway.authenticate(recorder, request); !ok || id != "codex-reset" {
		t.Fatalf("token auth = %q %v", id, ok)
	}

	request.Header.Set("X-Plugin-ID", "other")
	recorder = httptest.NewRecorder()
	if _, ok := gateway.authenticate(recorder, request); ok {
		t.Fatal("mismatched X-Plugin-ID must be rejected")
	}
}

func TestGatewayRejectsPlaceholderToken(t *testing.T) {
	if err := validatePluginToken("change-me-too"); err == nil {
		t.Fatal("placeholder token must be rejected")
	}
}

func int64Pointer(value int64) *int64 { return &value }
