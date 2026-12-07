package plugin

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/zjutjh/jxh-go/internal/management/auth"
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

func TestRuntimeSendsPluginToken(t *testing.T) {
	var commandAuth, observeAuth string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/command":
			commandAuth = r.Header.Get("Authorization")
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"handled":true,"reply":{"text":"ok"}}`))
		case "/event":
			observeAuth = r.Header.Get("Authorization")
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	dir := t.TempDir()
	manifest := "id: demo\nname: Demo\nversion: 0.1.0\ncommands:\n  - name: /demo\n    url: " + server.URL + "/command\n"
	if err := os.WriteFile(filepath.Join(dir, "demo", "plugin.yaml"), []byte(manifest), 0o600); err != nil {
		if mkdirErr := os.MkdirAll(filepath.Join(dir, "demo"), 0o700); mkdirErr != nil {
			t.Fatal(mkdirErr)
		}
		if err = os.WriteFile(filepath.Join(dir, "demo", "plugin.yaml"), []byte(manifest), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	runtime, err := NewRuntime(RuntimeOptions{
		Catalog: NewCatalog(dir), Settings: &Service{},
		PluginToken: func(string) string { return "secret-token" },
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := runtime.DispatchCommand(context.Background(), "demo", "/demo", MessageEvent{GroupID: 1}); err != nil {
		t.Fatal(err)
	}
	if commandAuth != "Bearer secret-token" {
		t.Fatalf("command authorization = %q", commandAuth)
	}
	runtime.sendObserve(context.Background(), observeTask{
		pluginID: "demo", url: server.URL + "/event", event: MessageEvent{GroupID: 1},
	})
	if observeAuth != "Bearer secret-token" {
		t.Fatalf("observe authorization = %q", observeAuth)
	}
}

type testSettingsStore struct{}

func (testSettingsStore) LoadAllPluginSettings(context.Context) ([]Setting, error) { return nil, nil }
func (testSettingsStore) ListPluginSettings(context.Context, string) ([]Setting, error) {
	return nil, nil
}
func (testSettingsStore) ListGroupPluginSettings(context.Context, int64) ([]Setting, error) {
	return nil, nil
}
func (testSettingsStore) UpdatePluginSetting(context.Context, UpdateSettingMutation) (Setting, error) {
	return Setting{}, nil
}

type testGroupStore struct {
	items []GroupInfo
}

func (s testGroupStore) ListPluginGroups(_ context.Context, query GroupListQuery) (GroupPageInfo, error) {
	items := make([]GroupInfo, 0, len(s.items))
	for _, item := range s.items {
		if query.Cursor != "" {
			itemID, _ := strconv.ParseInt(item.ID, 10, 64)
			cursorID, _ := strconv.ParseInt(query.Cursor, 10, 64)
			if itemID <= cursorID {
				continue
			}
		}
		items = append(items, item)
	}
	return GroupPageInfo{Items: items}, nil
}
func (testGroupStore) GetPluginGroup(context.Context, string) (GroupInfo, bool, error) {
	return GroupInfo{}, false, nil
}

func TestListGroupsUsesNumericCursor(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "demo"), 0o700); err != nil {
		t.Fatal(err)
	}
	manifest := "id: demo\nname: Demo\nversion: 0.1.0\n"
	if err := os.WriteFile(filepath.Join(dir, "demo", "plugin.yaml"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	service, err := NewService(Options{
		Catalog: NewCatalog(dir), Store: testSettingsStore{}, Now: time.Now,
		Groups: testGroupStore{items: []GroupInfo{
			{ID: "999", Name: "999"}, {ID: "1000", Name: "1000"}, {ID: "20000", Name: "20000"},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	page, err := service.ListGroups(context.Background(), auth.Principal{Role: auth.RoleSuperAdmin}, "demo", GroupQuery{Cursor: "999", Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	got := make([]string, 0, len(page.Items))
	for _, item := range page.Items {
		got = append(got, item.Group.ID)
	}
	want := []string{"1000", "20000"}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("groups = %v, want %v", got, want)
	}
}
