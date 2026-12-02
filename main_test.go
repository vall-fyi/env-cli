package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// The test binary doubles as the child process for `run`.
func TestMain(m *testing.M) {
	if os.Getenv("VALL_ENV_HELPER") == "1" {
		fmt.Printf("DB_URL=%s MODE=%s\n", os.Getenv("DB_URL"), os.Getenv("MODE"))
		os.Exit(3)
	}
	os.Exit(m.Run())
}

type fakeVar struct {
	Value  string
	Secret bool
	Ver    int
}

// fakeEnv mimics Env's REST API v1 for project "shop": dev is open, prod is protected (only the admin token reads
// its secret values), the agent token never reads secrets. Errors are {"error": "…"} like the real API.
func fakeEnv(t *testing.T) *httptest.Server {
	var mu sync.Mutex
	vars := map[string]map[string]*fakeVar{
		"dev":  {"DB_URL": {"postgres://dev", true, 1}, "MODE": {"debug", false, 1}},
		"prod": {"DB_URL": {"postgres://prod", true, 2}},
	}
	tokens := map[string]string{"tok-admin": "admin", "tok-member": "member", "tok-agent": "agent"}
	fail := func(w http.ResponseWriter, code int, msg string) {
		w.WriteHeader(code)
		json.NewEncoder(w).Encode(map[string]string{"error": msg})
	}
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		role, ok := tokens[strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")]
		if !ok {
			fail(w, 401, "invalid token")
			return
		}
		canRead := func(env string) bool { return role != "agent" && (env != "prod" || role == "admin") }
		parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/api/v1/"), "/")
		enc := json.NewEncoder(w)
		switch {
		case r.URL.Path == "/api/v1/whoami":
			enc.Encode(map[string]any{"actor": "token:" + role, "kind": role, "scopes": map[string]bool{"meta:read": true}, "project": "*", "env": "*"})
		case r.URL.Path == "/api/v1/projects":
			enc.Encode([]map[string]any{{"slug": "shop", "name": "Shop"}})
		case len(parts) >= 2 && parts[1] != "shop":
			fail(w, 404, "project "+parts[1]+" not found")
		case len(parts) == 3:
			enc.Encode([]map[string]any{{"slug": "dev", "protected": false}, {"slug": "prod", "protected": true}})
		case len(parts) == 5 && parts[4] == "import":
			var b struct {
				Dotenv string
				Secret bool
			}
			json.NewDecoder(r.Body).Decode(&b)
			n := 0
			for _, l := range strings.Split(b.Dotenv, "\n") {
				if k, v, ok := strings.Cut(l, "="); ok {
					vars[parts[3]][k] = &fakeVar{v, b.Secret, 1}
					n++
				}
			}
			enc.Encode(map[string]int{"imported": n})
		case len(parts) == 5 && parts[4] == "vars":
			vs, out := vars[parts[3]], []map[string]any{}
			if r.URL.Query().Get("values") == "1" && !canRead(parts[3]) {
				fail(w, 403, "forbidden: no secrets:read on shop/"+parts[3])
				return
			}
			for k, v := range vs {
				m := map[string]any{"key": k, "secret": v.Secret, "version": v.Ver}
				if !v.Secret || r.URL.Query().Get("values") == "1" {
					m["value"] = v.Value
				}
				out = append(out, m)
			}
			enc.Encode(out)
		case len(parts) == 6:
			env, key := parts[3], parts[5]
			v := vars[env][key]
			switch r.Method {
			case "GET":
				if v == nil {
					fail(w, 404, key+" not found in shop/"+env)
				} else if v.Secret && !canRead(env) {
					fail(w, 403, "forbidden: no secrets:read on shop/"+env)
				} else {
					enc.Encode(map[string]any{"key": key, "secret": v.Secret, "value": v.Value, "version": v.Ver})
				}
			case "PUT":
				var b struct {
					Value    string
					Secret   bool
					Generate int
				}
				json.NewDecoder(r.Body).Decode(&b)
				if b.Generate > 0 {
					b.Value = strings.Repeat("x", b.Generate)
				}
				if v == nil {
					v = &fakeVar{}
					vars[env][key] = v
				}
				v.Value, v.Secret, v.Ver = b.Value, b.Secret, v.Ver+1
				enc.Encode(map[string]any{"key": key, "secret": v.Secret, "version": v.Ver})
			case "DELETE":
				delete(vars[env], key)
				enc.Encode(map[string]bool{"deleted": true})
			}
		default:
			fail(w, 404, "not found")
		}
	}))
}

func setup(t *testing.T, token string) string {
	srv := fakeEnv(t)
	t.Cleanup(srv.Close)
	t.Setenv("VALL_ENV_CONFIG", filepath.Join(t.TempDir(), "config.json"))
	t.Setenv("VALL_ENV_URL", srv.URL)
	t.Setenv("VALL_ENV_TOKEN", token)
	t.Setenv("VALL_ENV_PROJECT", "shop")
	t.Setenv("VALL_ENV_ENV", "")
	return srv.URL
}

func cli(t *testing.T, stdin string, args ...string) (int, string, error) {
	t.Helper()
	var out bytes.Buffer
	code, err := run(args, strings.NewReader(stdin), &out, &bytes.Buffer{})
	return code, out.String(), err
}

func TestReadAndWrite(t *testing.T) {
	setup(t, "tok-member")
	if _, out, err := cli(t, "", "projects"); err != nil || out != "shop\tShop\n" {
		t.Fatalf("projects: %q %v", out, err)
	}
	if _, out, _ := cli(t, "", "envs"); out != "dev\nprod\tprotected\n" {
		t.Fatalf("envs: %q", out)
	}
	if _, out, _ := cli(t, "", "get", "DB_URL"); out != "postgres://dev\n" {
		t.Fatalf("get: %q", out)
	}
	if _, out, _ := cli(t, "", "set", "API_KEY=a=b", "-e", "dev"); out != "API_KEY set (v1)\n" {
		t.Fatalf("set: %q", out)
	}
	cli(t, "", "set", "--config", "LOG=info")
	cli(t, "", "set", "--generate", "32", "SESSION")
	_, out, _ := cli(t, "", "ls")
	if !strings.Contains(out, "API_KEY\tsecret\tv1") || !strings.Contains(out, "LOG\tinfo\tv1") || strings.Contains(out, "postgres") {
		t.Fatalf("ls: %q", out)
	}
	if _, out, _ := cli(t, "", "get", "API_KEY"); out != "a=b\n" {
		t.Fatalf("value with '=': %q", out)
	}
	cli(t, "", "unset", "API_KEY")
	if code, _, err := cli(t, "", "get", "API_KEY"); code != 1 || err.Error() != "API_KEY not found in shop/dev" {
		t.Fatalf("after unset: %d %v", code, err)
	}
}

func TestProtectedAndAgentRules(t *testing.T) {
	setup(t, "tok-member")
	for _, args := range [][]string{{"get", "DB_URL", "-e", "prod"}, {"export", "--env=prod"}, {"run", "-e", "prod", "--", "true"}} {
		code, _, err := cli(t, "", args...)
		if code != 1 || err == nil || err.Error() != "forbidden: no secrets:read on shop/prod" {
			t.Fatalf("member %v: %d %v (the API's error must come through as is)", args, code, err)
		}
	}
	t.Setenv("VALL_ENV_TOKEN", "tok-admin")
	if _, out, err := cli(t, "", "get", "-e", "prod", "DB_URL"); out != "postgres://prod\n" {
		t.Fatalf("admin reads protected: %q %v", out, err)
	}
	t.Setenv("VALL_ENV_TOKEN", "tok-agent")
	if _, _, err := cli(t, "", "export"); err == nil || !strings.Contains(err.Error(), "forbidden") {
		t.Fatalf("agent export must fail: %v", err)
	}
	if _, out, _ := cli(t, "", "set", "NEW=1"); out != "NEW set (v1)\n" {
		t.Fatalf("agent may write: %q", out)
	}
}

func TestExportImportRoundTrip(t *testing.T) {
	setup(t, "tok-member")
	cli(t, "", "set", "MULTI=line1\nsay \"hi\" \\o/")
	_, out, err := cli(t, "", "export")
	if err != nil {
		t.Fatal(err)
	}
	want := `DB_URL="postgres://dev"` + "\n" + `MODE="debug"` + "\n" + `MULTI="line1\nsay \"hi\" \\o/"` + "\n"
	if out != want {
		t.Fatalf("export:\n%s\nwant:\n%s", out, want)
	}
	f := filepath.Join(t.TempDir(), ".env")
	os.WriteFile(f, []byte("A=1\nB=2\n"), 0o600)
	if _, out, _ := cli(t, "", "import", f); out != "Imported 2 variables into shop/dev\n" {
		t.Fatalf("import: %q", out)
	}
	if _, out, _ := cli(t, "C=3\n", "import", "-", "--config"); out != "Imported 1 variables into shop/dev\n" {
		t.Fatalf("import stdin: %q", out)
	}
	if _, out, _ := cli(t, "", "ls"); !strings.Contains(out, "C\t3\tv1") {
		t.Fatalf("--config import: %q", out)
	}
}

func TestRunInjectsAndKeepsExitCode(t *testing.T) {
	setup(t, "tok-member")
	t.Setenv("VALL_ENV_HELPER", "1")
	t.Setenv("MODE", "from-shell")
	code, out, err := cli(t, "", "run", "--", os.Args[0])
	if err != nil || code != 3 || out != "DB_URL=postgres://dev MODE=debug\n" {
		t.Fatalf("run: %d %q %v", code, out, err)
	}
}

func TestLoginAndErrors(t *testing.T) {
	url := setup(t, "")
	if _, _, err := cli(t, "", "projects"); err == nil || !strings.Contains(err.Error(), "vall-env login") {
		t.Fatalf("no token: %v", err)
	}
	if _, _, err := cli(t, "", "login", "bad"); err == nil || err.Error() != "invalid token" {
		t.Fatalf("bad login: %v", err)
	}
	if _, out, err := cli(t, "tok-admin\n", "login"); err != nil || !strings.Contains(out, "token:admin") {
		t.Fatalf("login: %q %v", out, err)
	}
	b, _ := os.ReadFile(os.Getenv("VALL_ENV_CONFIG"))
	var saved config
	json.Unmarshal(b, &saved)
	if saved.Token != "tok-admin" || saved.URL != url {
		t.Fatalf("saved config: %s", b)
	}
	if st, _ := os.Stat(os.Getenv("VALL_ENV_CONFIG")); st.Mode().Perm() != 0o600 && os.PathSeparator == '/' {
		t.Fatalf("config mode %v", st.Mode())
	}
	if _, out, _ := cli(t, "", "whoami"); !strings.Contains(out, "kind:    admin") {
		t.Fatalf("whoami after login: %q", out)
	}
	if code, _, _ := cli(t, "", "nope"); code != 2 {
		t.Fatal("unknown command must exit 2")
	}
	if got := errorMessage("402 Payment Required", []byte(`{"error":{"code":"plan_limit_reached","message":"Limit reached.","details":{"upgradeUrl":"https://accounts.vall.fyi/billing"}}}`)); got != "Limit reached. Upgrade: https://accounts.vall.fyi/billing" {
		t.Fatalf("platform error shape: %q", got)
	}
}

func TestProjectFile(t *testing.T) {
	setup(t, "tok-member")
	t.Setenv("VALL_ENV_PROJECT", "")
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, ".vall-env.json"), []byte(`{"project":"shop","env":"prod"}`), 0o644)
	sub := filepath.Join(dir, "a", "b")
	os.MkdirAll(sub, 0o755)
	wd, _ := os.Getwd()
	os.Chdir(sub)
	defer os.Chdir(wd)
	if c := resolve(opts{}); c.Project != "shop" || c.Env != "prod" {
		t.Fatalf("project file from a parent dir: %+v", c)
	}
	if c := resolve(opts{env: "dev"}); c.Env != "dev" {
		t.Fatalf("flag beats project file: %+v", c)
	}
}
