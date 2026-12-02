// vall-env: a command line client for vAll Env (https://env.vall.fyi), standard library only.
package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

var version = "dev" // set by the release build: -ldflags "-X main.version=v1.2.3"

const defaultURL = "https://env.vall.fyi"

const usage = `vall-env: environment variables from vAll Env (https://env.vall.fyi)

Usage:
  vall-env login [--url URL] [TOKEN]       save a token (vk_live_…); reads it from stdin if not given
  vall-env whoami                          the token's kind, scopes and limits
  vall-env projects                        list projects
  vall-env envs                            list the project's environments
  vall-env ls                              list variables (secret values hidden)
  vall-env get KEY                         print one value
  vall-env set KEY=VALUE [KEY=VALUE …]     create or update (secret by default; --config for plain config)
  vall-env set --generate N KEY            let the server pick a random value (never shown)
  vall-env unset KEY [KEY …]               delete variables
  vall-env export                          print the environment as a .env file
  vall-env import FILE                     import a .env file (- for stdin; --config imports as config)
  vall-env run -- CMD [ARGS …]             run a command with the variables injected
  vall-env version

Options: -p/--project P, -e/--env E (default dev), --url URL.
Settings, highest first: flags, VALL_ENV_URL / VALL_ENV_TOKEN / VALL_ENV_PROJECT / VALL_ENV_ENV,
.vall-env.json ({"project": "…", "env": "…"}) in this or a parent directory, ~/.config/vall-env/config.json.
`

type config struct {
	URL     string `json:"url,omitempty"`
	Token   string `json:"token,omitempty"`
	Project string `json:"project,omitempty"`
	Env     string `json:"env,omitempty"`
}

// opts are the parsed command line: positional args, flags, and everything after "--".
type opts struct {
	args              []string
	project, env, url string
	config            bool
	generate          int
	rest              []string
}

func parse(argv []string) (o opts, err error) {
	for i := 0; i < len(argv); i++ {
		a := argv[i]
		val := func() string {
			if k, v, ok := strings.Cut(a, "="); ok && strings.HasPrefix(k, "--") {
				return v
			}
			i++
			if i >= len(argv) {
				err = fmt.Errorf("%s needs a value", a)
				return ""
			}
			return argv[i]
		}
		name, _, _ := strings.Cut(a, "=")
		switch {
		case a == "--":
			o.rest = argv[i+1:]
			return o, nil
		case a == "-p" || name == "--project":
			o.project = val()
		case a == "-e" || name == "--env":
			o.env = val()
		case name == "--url":
			o.url = val()
		case a == "--config":
			o.config = true
		case name == "--generate":
			if o.generate, err = strconv.Atoi(val()); err != nil {
				return o, fmt.Errorf("--generate needs a number")
			}
		case a == "-h" || a == "--help":
			o.args = append([]string{"help"}, o.args...)
		case len(a) > 1 && a[0] == '-' && a != "-":
			return o, fmt.Errorf("unknown option %s", a)
		default:
			o.args = append(o.args, a)
		}
		if err != nil {
			return o, err
		}
	}
	return o, nil
}

func configPath() string {
	if p := os.Getenv("VALL_ENV_CONFIG"); p != "" {
		return p
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		dir = "."
	}
	return filepath.Join(dir, "vall-env", "config.json")
}

func readJSON(path string, v any) {
	if b, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(b, v)
	}
}

// projectFile finds .vall-env.json in the working directory or a parent.
func projectFile() (c config) {
	dir, _ := os.Getwd()
	for dir != "" {
		p := filepath.Join(dir, ".vall-env.json")
		if _, err := os.Stat(p); err == nil {
			readJSON(p, &c)
			return
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return
		}
		dir = parent
	}
	return
}

func first(v ...string) string {
	for _, s := range v {
		if s != "" {
			return s
		}
	}
	return ""
}

func resolve(o opts) config {
	var user config
	readJSON(configPath(), &user)
	pf := projectFile()
	return config{
		URL:     strings.TrimRight(first(o.url, os.Getenv("VALL_ENV_URL"), pf.URL, user.URL, defaultURL), "/"),
		Token:   first(os.Getenv("VALL_ENV_TOKEN"), user.Token),
		Project: first(o.project, os.Getenv("VALL_ENV_PROJECT"), pf.Project, user.Project),
		Env:     first(o.env, os.Getenv("VALL_ENV_ENV"), pf.Env, user.Env, "dev"),
	}
}

type client struct {
	cfg  config
	http *http.Client
}

// apiError is the API's own message, shown as it comes.
type apiError struct {
	Status  int
	Message string
}

func (e *apiError) Error() string { return e.Message }

func (c *client) do(method, path string, body, out any) error {
	if c.cfg.Token == "" {
		return errors.New("no token: run `vall-env login` or set VALL_ENV_TOKEN (create one at " + c.cfg.URL + "/tokens)")
	}
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, c.cfg.URL+"/api/v1"+path, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.cfg.Token)
	req.Header.Set("User-Agent", "vall-env/"+version)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(res.Body, 16<<20))
	if res.StatusCode >= 300 {
		return &apiError{res.StatusCode, errorMessage(res.Status, raw)}
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("unexpected response from %s: %v", c.cfg.URL, err)
	}
	return nil
}

// errorMessage reads {"error": "msg"} or the platform's {"error": {"message": …, "details": {"upgradeUrl": …}}}.
func errorMessage(status string, raw []byte) string {
	var e struct {
		Error json.RawMessage `json:"error"`
	}
	if json.Unmarshal(raw, &e) == nil && len(e.Error) > 0 {
		var s string
		if json.Unmarshal(e.Error, &s) == nil {
			return s
		}
		var o struct {
			Message string `json:"message"`
			Details struct {
				UpgradeURL string `json:"upgradeUrl"`
			} `json:"details"`
		}
		if json.Unmarshal(e.Error, &o) == nil && o.Message != "" {
			if o.Details.UpgradeURL != "" {
				return o.Message + " Upgrade: " + o.Details.UpgradeURL
			}
			return o.Message
		}
	}
	if t := strings.TrimSpace(string(raw)); t != "" && len(t) < 300 {
		return status + ": " + t
	}
	return status
}

func (c *client) envPath(suffix string) (string, error) {
	if c.cfg.Project == "" {
		return "", errors.New("no project: pass -p, set VALL_ENV_PROJECT, or add \"project\" to .vall-env.json")
	}
	return "/projects/" + url.PathEscape(c.cfg.Project) + "/envs/" + url.PathEscape(c.cfg.Env) + suffix, nil
}

type variable struct {
	Key     string  `json:"key"`
	Secret  bool    `json:"secret"`
	Value   *string `json:"value"`
	Version int     `json:"version"`
}

func (c *client) values() (map[string]string, error) {
	p, err := c.envPath("/vars?values=1")
	if err != nil {
		return nil, err
	}
	var vs []variable
	if err := c.do("GET", p, nil, &vs); err != nil {
		return nil, err
	}
	m := map[string]string{}
	for _, v := range vs {
		if v.Value != nil {
			m[v.Key] = *v.Value
		}
	}
	return m, nil
}

// quote writes a value the way Env's .env parser reads it back: double quotes with \n, \" and \\ escaped.
func quote(v string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`).Replace(v) + `"`
}

func sortedKeys(m map[string]string) []string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}

func main() {
	code, err := run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr)
	if err != nil {
		fmt.Fprintln(os.Stderr, "vall-env:", err)
	}
	os.Exit(code)
}

// run executes one command and returns the exit code.
func run(argv []string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	o, err := parse(argv)
	if err != nil {
		return 2, err
	}
	if len(o.args) == 0 {
		if o.rest != nil {
			o.args = []string{"run"}
		} else {
			fmt.Fprint(stdout, usage)
			return 0, nil
		}
	}
	c := &client{cfg: resolve(o), http: &http.Client{Timeout: 30 * time.Second}}
	cmd, args := o.args[0], o.args[1:]
	switch cmd {
	case "help":
		fmt.Fprint(stdout, usage)
	case "version":
		fmt.Fprintln(stdout, "vall-env", version)

	case "login":
		tok := ""
		if len(args) > 0 {
			tok = args[0]
		} else {
			fmt.Fprint(stderr, "Token (create one at "+c.cfg.URL+"/tokens): ")
			line, _ := bufio.NewReader(stdin).ReadString('\n')
			tok = strings.TrimSpace(line)
		}
		if tok == "" {
			return 2, errors.New("no token given")
		}
		c.cfg.Token = tok
		var who map[string]any
		if err := c.do("GET", "/whoami", nil, &who); err != nil {
			return 1, err
		}
		var saved config
		path := configPath()
		readJSON(path, &saved)
		saved.Token = tok
		if c.cfg.URL != defaultURL {
			saved.URL = c.cfg.URL
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return 1, err
		}
		b, _ := json.MarshalIndent(saved, "", "  ")
		if err := os.WriteFile(path, append(b, '\n'), 0o600); err != nil {
			return 1, err
		}
		fmt.Fprintf(stdout, "Logged in as %v. Token saved to %s\n", who["actor"], path)

	case "whoami":
		var w struct {
			Actor   string          `json:"actor"`
			Kind    string          `json:"kind"`
			Scopes  map[string]bool `json:"scopes"`
			Project string          `json:"project"`
			Env     string          `json:"env"`
		}
		if err := c.do("GET", "/whoami", nil, &w); err != nil {
			return 1, err
		}
		var sc []string
		for s, ok := range w.Scopes {
			if ok {
				sc = append(sc, s)
			}
		}
		sort.Strings(sc)
		fmt.Fprintf(stdout, "%s\nkind:    %s\nscopes:  %s\nproject: %s\nenv:     %s\nserver:  %s\n",
			w.Actor, w.Kind, strings.Join(sc, ", "), first(w.Project, "*"), first(w.Env, "*"), c.cfg.URL)

	case "projects":
		var ps []struct{ Slug, Name string }
		if err := c.do("GET", "/projects", nil, &ps); err != nil {
			return 1, err
		}
		for _, p := range ps {
			fmt.Fprintf(stdout, "%s\t%s\n", p.Slug, p.Name)
		}

	case "envs":
		if c.cfg.Project == "" {
			return 2, errors.New("no project: pass -p, set VALL_ENV_PROJECT, or add \"project\" to .vall-env.json")
		}
		var es []struct {
			Slug      string `json:"slug"`
			Protected bool   `json:"protected"`
		}
		if err := c.do("GET", "/projects/"+url.PathEscape(c.cfg.Project)+"/envs", nil, &es); err != nil {
			return 1, err
		}
		for _, e := range es {
			if e.Protected {
				fmt.Fprintf(stdout, "%s\tprotected\n", e.Slug)
			} else {
				fmt.Fprintln(stdout, e.Slug)
			}
		}

	case "ls":
		p, err := c.envPath("/vars")
		if err != nil {
			return 2, err
		}
		var vs []variable
		if err := c.do("GET", p, nil, &vs); err != nil {
			return 1, err
		}
		for _, v := range vs {
			switch {
			case v.Secret:
				fmt.Fprintf(stdout, "%s\tsecret\tv%d\n", v.Key, v.Version)
			case v.Value != nil:
				fmt.Fprintf(stdout, "%s\t%s\tv%d\n", v.Key, *v.Value, v.Version)
			default:
				fmt.Fprintf(stdout, "%s\tconfig\tv%d\n", v.Key, v.Version)
			}
		}

	case "get":
		if len(args) != 1 {
			return 2, errors.New("usage: vall-env get KEY")
		}
		p, err := c.envPath("/vars/" + url.PathEscape(args[0]))
		if err != nil {
			return 2, err
		}
		var v variable
		if err := c.do("GET", p, nil, &v); err != nil {
			return 1, err
		}
		if v.Value == nil {
			return 1, fmt.Errorf("%s: value not readable with this token", args[0])
		}
		fmt.Fprintln(stdout, *v.Value)

	case "set":
		if len(args) == 0 {
			return 2, errors.New("usage: vall-env set KEY=VALUE … | vall-env set --generate N KEY")
		}
		for _, a := range args {
			body := map[string]any{"secret": !o.config}
			key, val, ok := strings.Cut(a, "=")
			switch {
			case o.generate > 0 && !ok:
				body["generate"] = o.generate
			case o.generate > 0:
				return 2, errors.New("--generate takes KEY, not KEY=VALUE")
			case !ok:
				return 2, fmt.Errorf("%s: expected KEY=VALUE", a)
			default:
				body["value"] = val
			}
			p, err := c.envPath("/vars/" + url.PathEscape(key))
			if err != nil {
				return 2, err
			}
			var r struct{ Version int }
			if err := c.do("PUT", p, body, &r); err != nil {
				return 1, err
			}
			fmt.Fprintf(stdout, "%s set (v%d)\n", key, r.Version)
		}

	case "unset":
		if len(args) == 0 {
			return 2, errors.New("usage: vall-env unset KEY …")
		}
		for _, k := range args {
			p, err := c.envPath("/vars/" + url.PathEscape(k))
			if err != nil {
				return 2, err
			}
			if err := c.do("DELETE", p, nil, nil); err != nil {
				return 1, err
			}
			fmt.Fprintf(stdout, "%s deleted\n", k)
		}

	case "export":
		m, err := c.values()
		if err != nil {
			return 1, err
		}
		for _, k := range sortedKeys(m) {
			fmt.Fprintf(stdout, "%s=%s\n", k, quote(m[k]))
		}

	case "import":
		if len(args) != 1 {
			return 2, errors.New("usage: vall-env import FILE (- for stdin)")
		}
		var src []byte
		if args[0] == "-" {
			src, err = io.ReadAll(stdin)
		} else {
			src, err = os.ReadFile(args[0])
		}
		if err != nil {
			return 1, err
		}
		p, err := c.envPath("/import")
		if err != nil {
			return 2, err
		}
		var r struct{ Imported int }
		if err := c.do("POST", p, map[string]any{"dotenv": string(src), "secret": !o.config}, &r); err != nil {
			return 1, err
		}
		fmt.Fprintf(stdout, "Imported %d variables into %s/%s\n", r.Imported, c.cfg.Project, c.cfg.Env)

	case "run":
		if len(o.rest) == 0 {
			return 2, errors.New("usage: vall-env run -- CMD [ARGS …]")
		}
		m, err := c.values()
		if err != nil {
			return 1, err
		}
		env := os.Environ()
		for _, k := range sortedKeys(m) {
			env = append(env, k+"="+m[k]) // later entries win: Env's values override the shell
		}
		x := exec.Command(o.rest[0], o.rest[1:]...)
		x.Env, x.Stdin, x.Stdout, x.Stderr = env, stdin, stdout, stderr
		if err := x.Start(); err != nil {
			return 127, err
		}
		sig := make(chan os.Signal, 4)
		signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
		go func() {
			for s := range sig {
				_ = x.Process.Signal(s)
			}
		}()
		err = x.Wait()
		signal.Stop(sig)
		close(sig)
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			if ee.ExitCode() >= 0 {
				return ee.ExitCode(), nil
			}
			return 1, nil // killed by a signal
		}
		if err != nil {
			return 1, err
		}

	default:
		return 2, fmt.Errorf("unknown command %q (vall-env help)", cmd)
	}
	return 0, nil
}
