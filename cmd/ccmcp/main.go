package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/tmc/cc/ccredact"
	"github.com/tmc/cc/internal/mcpconfig"
)

func main() {
	if len(os.Args) == 2 && os.Args[1] == "fixture" {
		if err := fixture(); err != nil {
			os.Exit(1)
		}
		return
	}
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

const usage = `usage: ccmcp command [options] [name]
  list | get NAME | doctor | check | diff | sync [-write] [-replace]
  add NAME -- COMMAND [ARGS...] | add NAME -url URL
  remove NAME | enable NAME -harness H | disable NAME -harness H
  catalog list | catalog add NAME -- COMMAND [ARGS...] | catalog remove NAME
  use NAME... | probe NAME [-timeout 10s]
  paths | harnesses [-verify [H]] | explain NAME | duplicates | conflicts
  import -from H [NAME...] | adopt NAME -from H [-write]
  profile create NAME SERVER... | profile list | profile remove NAME
  targets [-harness H,...] [-exclude H,...] [-write]
  plan [-resolve NAME,...] | apply ID | history | rollback ID | prune [-write]
  snapshot | tools [NAME] | budget | bench NAME | logs NAME | overlay
  allow NAME TOOL... | deny NAME TOOL... [-harness H]
  observe | usage | unused | recommend [-since 30d] [TRANSCRIPT...]
Options:
  -catalog           import or adopt into the private catalog
  -all               include all scopes or probe all selected servers
  -duplicates        show only repeated names
  -disabled          show only disabled declarations
  -search TEXT       filter discovered tools
  -n COUNT           number of benchmark trials
  -resolve NAMES     allow replacement of these server names
  -verify            test native discovery with an isolated fixture
  -env KEY=VALUE     set stdio environment on add (repeatable)
  -header KEY=VALUE  set HTTP header on add (repeatable)
  -global            use user files instead of project files
  -dir DIR           select project directory
  -harness H,...     select targets (claude,codex,cursor,gemini,grok,opencode,pi;
                     user scope also supports nac,agy,antigravity)
  -json              emit JSON records
  -show-origin       include file paths
  -replace           resolve conflicting definitions in favor of the source
  -write             apply sync, import, adopt, targets or prune
`

type options struct {
	catalog                               bool
	all, duplicates, disabled, verify     bool
	from, exclude, resolve, search, since string
	trials                                int

	action, dir, harness, url            string
	global, write, replace, json, origin bool
	names, command                       []string
	env, headers                         map[string]string
	timeout                              time.Duration
}

func parse(args []string) (options, error) {
	var o options
	if len(args) == 0 {
		return o, errors.New("missing command")
	}
	o.action = args[0]
	args = args[1:]
	if o.action == "catalog" || o.action == "profile" {
		if len(args) == 0 {
			return o, errors.New("missing subcommand")
		}
		o.action += " " + args[0]
		args = args[1:]
	}
	fs := flag.NewFlagSet("ccmcp", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.BoolVar(&o.catalog, "catalog", false, "")
	fs.BoolVar(&o.all, "all", false, "")
	fs.BoolVar(&o.duplicates, "duplicates", false, "")
	fs.BoolVar(&o.disabled, "disabled", false, "")
	fs.BoolVar(&o.verify, "verify", false, "")
	fs.StringVar(&o.from, "from", "", "")
	fs.StringVar(&o.exclude, "exclude", "", "")
	fs.StringVar(&o.resolve, "resolve", "", "")
	fs.StringVar(&o.search, "search", "", "")
	fs.StringVar(&o.since, "since", "30d", "")
	fs.IntVar(&o.trials, "n", 3, "")
	fs.BoolVar(&o.global, "global", false, "")
	fs.BoolVar(&o.json, "json", false, "")
	fs.BoolVar(&o.origin, "show-origin", false, "")
	fs.BoolVar(&o.write, "write", false, "")
	fs.BoolVar(&o.replace, "replace", false, "")
	fs.StringVar(&o.dir, "dir", "", "")
	fs.StringVar(&o.harness, "harness", "", "")
	fs.StringVar(&o.url, "url", "", "")
	o.env = map[string]string{}
	o.headers = map[string]string{}
	for key, dst := range map[string]map[string]string{"env": o.env, "header": o.headers} {
		fs.Func(key, "", func(arg string) error {
			k, v, ok := strings.Cut(arg, "=")
			if !ok || strings.TrimSpace(k) == "" {
				return errors.New("expected KEY=VALUE")
			}
			dst[k] = v
			return nil
		})
	}
	fs.DurationVar(&o.timeout, "timeout", 10*time.Second, "")
	if i := slices.Index(args, "--"); i >= 0 {
		o.command = args[i+1:]
		args = args[:i]
	}
	for len(args) > 0 {
		if err := fs.Parse(args); err != nil {
			return o, errors.New("invalid option or value")
		}
		args = fs.Args()
		if len(args) > 0 {
			o.names = append(o.names, args[0])
			args = args[1:]
		}
	}
	if o.harness != "" {
		parts := strings.Split(o.harness, ",")
		for i, h := range parts {
			if h == "antigravity-cli" {
				parts[i] = "agy"
			}
		}
		o.harness = strings.Join(parts, ",")
	}
	if (o.action == "probe" || o.action == "bench") && !o.all && strings.Contains(o.harness, ",") {
		return o, errors.New("probe requires a single harness")
	}
	if !slices.Contains([]string{"sync", "import", "adopt", "targets", "prune"}, o.action) && o.write {
		return o, errors.New("unsupported -write command")
	}
	if o.replace && !slices.Contains([]string{"sync", "plan"}, o.action) {
		return o, errors.New("-replace requires sync")
	}
	add := o.action == "add" || o.action == "catalog add"
	if !add && (len(o.command) > 0 || o.url != "" || len(o.env)+len(o.headers) > 0) {
		return o, errors.New("transport options require add")
	}
	switch o.action {
	case "import", "adopt":
		if o.from == "" || strings.Contains(o.from, ",") || o.action == "adopt" && len(o.names) != 1 {
			return o, errors.New("select one -from harness and a name for adopt")
		}
	case "usage", "unused", "recommend":
	case "allow", "deny", "profile create":
		if len(o.names) < 2 {
			return o, errors.New("expected name and at least one item")
		}
	case "tools", "harnesses", "probe":
		if len(o.names) > 1 || o.action == "probe" && (o.all == (len(o.names) > 0)) {
			return o, errors.New("expected one name or -all")
		}
	case "list", "catalog list", "diff", "sync", "check", "doctor", "paths", "duplicates", "conflicts", "profile list", "targets", "plan", "history", "prune", "snapshot", "budget", "overlay", "observe":
		if len(o.names) != 0 {
			return o, errors.New("unexpected server name")
		}
	case "use":
		if len(o.names) == 0 {
			return o, errors.New("use requires at least one name")
		}
	case "get", "add", "remove", "enable", "disable", "explain", "profile remove", "apply", "rollback", "bench", "logs", "catalog add", "catalog remove":
		if len(o.names) != 1 || strings.TrimSpace(o.names[0]) == "" {
			return o, errors.New("expected one server name")
		}
	default:
		return o, errors.New("unknown command")
	}
	if len(o.env) > 0 && o.url != "" || len(o.headers) > 0 && len(o.command) > 0 {
		return o, errors.New("-env requires stdio and -header requires HTTP")
	}
	if add && (len(o.command) == 0) == (o.url == "") {
		return o, errors.New("specify either -- command or -url URL")
	}
	if o.harness != "" && (add || o.action == "use" || strings.HasPrefix(o.action, "catalog ")) {
		return o, errors.New("source edits do not accept -harness")
	}
	if (o.action == "enable" || o.action == "disable") && o.harness == "" {
		return o, errors.New("specify -harness for toggle")
	}
	if o.action == "bench" && o.all {
		return o, errors.New("bench requires one server")
	}
	if o.exclude != "" && o.action != "targets" {
		return o, errors.New("-exclude requires targets")
	}
	if o.catalog && o.action != "import" && o.action != "adopt" {
		return o, errors.New("-catalog requires import or adopt")
	}
	if o.action == "doctor" && o.all && o.global {
		return o, errors.New("select -global or -all")
	}
	if o.trials < 1 {
		return o, errors.New("trial count must be positive")
	}
	if o.global && o.all && o.action == "list" {
		return o, errors.New("select either -all or -global")
	}
	if o.timeout <= 0 {
		return o, errors.New("timeout must be positive")
	}
	return o, nil
}

type row struct {
	Plan       string `json:"plan,omitempty"`
	Comparison string `json:"comparison,omitempty"`
	Effective  string `json:"effective,omitempty"`
	Metrics    object `json:"metrics,omitempty"`

	Name    string   `json:"name"`
	Harness string   `json:"harness"`
	Scope   string   `json:"scope"`
	State   string   `json:"state"`
	Origin  string   `json:"origin,omitempty"`
	Fields  []string `json:"fields,omitempty"`
	Config  object   `json:"config,omitempty"`
	Tools   []string `json:"tools,omitempty"`
}

func run(args []string, out, stderr io.Writer) int {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		fmt.Fprint(out, usage)
		return 0
	}
	o, err := parse(args)
	if err != nil {
		fmt.Fprintln(stderr, "ccmcp:", err)
		fmt.Fprint(stderr, usage)
		return 2
	}
	if o.action == "observe" {
		return observe(os.Stdin, out, stderr)
	}
	rows, drift, err := o.execute()
	if o.json {
		if rows == nil {
			rows = []row{}
		}
		if e := json.NewEncoder(out).Encode(rows); e != nil && err == nil {
			err = e
		}
	} else if o.action == "overlay" && err == nil {
		overlay(out, rows)
	} else if o.action == "list" && !o.origin && o.harness == "" {
		matrix(out, rows)
	} else if len(rows) > 0 {
		w := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
		fmt.Fprintln(w, "SERVER\tSCOPE\tHARNESS\tSTATE\tDETAIL")
		for _, r := range rows {
			detail := strings.Join(r.Fields, ", ")
			if r.Config != nil {
				b, _ := json.Marshal(r.Config)
				detail = string(b)
			}
			if r.State == "connected" && r.Tools != nil {
				detail = fmt.Sprintf("%d tools %s", len(r.Tools), strings.Join(r.Tools, ", "))
			}
			if r.Plan != "" {
				detail += " plan=" + r.Plan
			}
			if r.Comparison != "" {
				detail += " " + r.Comparison
			}
			if r.Effective != "" {
				detail += " " + r.Effective
			}
			if r.Metrics != nil {
				b, _ := json.Marshal(r.Metrics)
				detail += " " + string(b)
			}
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s %s\n", r.Name, r.Scope, r.Harness, r.State, detail, r.Origin)
		}
		w.Flush()
	}
	if err != nil {
		fmt.Fprintln(stderr, "ccmcp:", err)
		return 2
	}
	if drift {
		return 1
	}
	return 0
}

func (o options) root() (string, error) {
	root, err := filepath.Abs(o.dir)
	if err != nil {
		return "", err
	}
	if o.dir == "" {
		for d := root; ; d = filepath.Dir(d) {
			if _, err := os.Stat(filepath.Join(d, ".git")); err == nil {
				root = d
				break
			}
			if filepath.Dir(d) == d {
				break
			}
		}
	}
	return root, nil
}
func (o options) files() ([]*file, error) {
	root, err := o.root()
	if err != nil {
		return nil, err
	}
	ts, err := targets(root, o.global)
	if err != nil {
		return nil, err
	}
	if o.catalog {
		ts = append([]target{{"catalog", filepath.Join(configDir(), "catalog.json")}}, ts...)
	} else if strings.HasPrefix(o.action, "catalog ") || o.action == "use" {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, err
		}
		dir := os.Getenv("XDG_CONFIG_HOME")
		if dir == "" {
			dir = filepath.Join(home, ".config")
		}
		cat := target{"catalog", filepath.Join(dir, "ccmcp/catalog.json")}
		if o.action == "use" {
			ts = []target{ts[0], cat}
		} else {
			ts = []target{cat}
		}
	} else if o.action == "add" || o.action == "remove" && o.harness == "" || o.action == "probe" && o.harness == "" {
		ts = ts[:1]
	}
	selected := map[string]bool{}
	if o.harness != "" {
		for _, h := range strings.Split(o.harness, ",") {
			selected[h] = true
		}
	}
	var files []*file
	for i, t := range ts {
		if i != 0 && o.harness != "" && !selected[t.name] {
			continue
		}
		delete(selected, t.name)
		f, err := t.read()
		if err != nil {
			return nil, err
		}
		files = append(files, f)
	}
	if len(selected) > 0 {
		return nil, fmt.Errorf("unknown or unavailable harness in this scope: %s", strings.Join(slices.Sorted(maps.Keys(selected)), ","))
	}
	return files, nil
}

func (o options) execute() ([]row, bool, error) {
	switch o.action {
	case "list", "explain", "duplicates", "conflicts", "overlay", "paths", "harnesses":
		return o.inventory()
	case "profile list", "profile create", "profile remove", "targets":
		return o.settings()
	case "history", "apply", "rollback":
		return o.transactions()
	case "tools", "budget", "probe", "bench", "logs":
		return o.runtime()
	case "usage", "unused", "recommend":
		return o.usageReport()
	}
	if o.action == "doctor" && o.all {
		o.all = false
		o.global = false
		rows, drift, err := o.execute()
		if err != nil {
			return nil, false, err
		}
		o.global = true
		more, other, err := o.execute()
		return append(rows, more...), drift || other, err
	}
	if o.action == "use" {
		names, err := expand(o.names)
		if err != nil {
			return nil, false, err
		}
		o.names = names
	}
	if o.action == "import" || o.action == "adopt" {
		if o.from == "antigravity-cli" {
			o.from = "agy"
		}
		o.harness = o.from
	}
	if o.action == "allow" || o.action == "deny" {
		if o.harness == "" {
			o.harness = "codex"
		}
	}
	var policy *file
	if slices.Contains([]string{"sync", "plan", "diff", "check", "prune", "doctor"}, o.action) && o.harness == "" {
		var err error
		policy, o.harness, err = o.selection()
		if err != nil {
			return nil, false, err
		}
	}
	files, err := o.files()
	if err != nil {
		return nil, false, err
	}
	var rows []row
	record := func(f *file, name, state string) *row {
		rows = append(rows, o.result(f, name, state))
		return &rows[len(rows)-1]
	}
	var drift bool
	switch o.action {
	case "add", "catalog add", "use":
		err = o.add(files, record)
	case "import", "adopt":
		err = o.adopt(files, record)
		if !o.write {
			return rows, len(rows) > 0, err
		}
	case "prune":
		err = o.prune(files, record)
		if !o.write {
			return rows, len(rows) > 0, err
		}
	case "snapshot":
		return o.commit(files, nil)
	case "enable", "disable", "remove", "catalog remove", "allow", "deny":
		err = o.edit(files, record)
	default:
		drift, err = o.inspect(files, record)
		if !o.write && o.action != "plan" {
			return rows, drift, err
		}
	}
	if err != nil {
		if !o.write {
			rows = nil
		}
		return rows, drift, err
	}
	if policy != nil {
		files = append(files, policy)
	}
	return o.commit(files, rows)
}

func (o options) result(f *file, name, state string) row {
	scope := "project"
	if o.global {
		scope = "user"
	}
	if o.catalog || strings.HasPrefix(o.action, "catalog ") {
		scope = "catalog"
	}
	r := row{Name: name, Harness: f.name, Scope: scope, State: state}
	if o.origin || o.action == "diff" || o.action == "sync" {
		r.Origin = f.path
	}
	return r
}

type recorder func(*file, string, string) *row

func (o options) add(files []*file, record recorder) error {
	src := files[0]
	var err error
	for _, name := range o.names {
		if _, ok := src.servers[name]; ok {
			return fmt.Errorf("%s already exists", name)
		}
		s := server{URL: o.url, Env: o.env, Headers: o.headers}
		if o.action == "use" {
			cat := files[1]
			m, _ := cat.servers[name].(object)
			s, err = cat.decode(m)
			if err != nil {
				return fmt.Errorf("%s: missing or invalid catalog entry", name)
			}
			if !o.global && !portable(s) {
				return errors.New("catalog entry may contain credentials; define it explicitly in the project")
			}
		} else if len(o.command) > 0 {
			if strings.TrimSpace(o.command[0]) == "" {
				return errors.New("empty command")
			}
			s.Command = o.command[0]
			s.Args = o.command[1:]
		}
		v := src.merge(nil, s)
		if _, err := src.decode(v); err != nil {
			return err
		}
		if err := src.set(name, v); err != nil {
			return err
		}
		record(src, name, "added")
	}
	return nil
}

func (o options) edit(files []*file, record recorder) error {
	name := o.names[0]
	for _, f := range files {
		if o.harness != "" && !slices.Contains(strings.Split(o.harness, ","), f.name) {
			continue
		}
		m, ok := f.servers[name].(object)
		if !ok {
			return fmt.Errorf("%s: %s not found", f.name, name)
		}
		switch o.action {
		case "allow", "deny":
			if err := o.filter(f, m); err != nil {
				return err
			}
			record(f, name, o.action).Tools = o.names[1:]
		case "remove", "catalog remove":
			if err := f.set(name, nil); err != nil {
				return err
			}
			record(f, name, "removed")
		default:
			k, b, err := f.toggle(o.action == "enable")
			if err != nil {
				return err
			}
			v := maps.Clone(m)
			v[k] = b
			if err := f.set(name, v); err != nil {
				return err
			}
			record(f, name, o.action+"d")
		}
	}
	return nil
}

func (o options) inspect(files []*file, record recorder) (bool, error) {
	src := files[0]
	var drift, conflict bool
	names := map[string]bool{}
	for _, f := range files {
		for name := range f.servers {
			names[name] = true
		}
	}
	if o.action == "get" {
		if !names[o.names[0]] {
			return false, errors.New("server not found")
		}
		names = map[string]bool{o.names[0]: true}
	}
	plan := o.action == "plan" || o.action == "sync" || o.action == "diff" || o.action == "check"
	for _, name := range slices.Sorted(maps.Keys(names)) {
		source, managed := src.servers[name]
		raw, _ := source.(object)
		want, bad := src.decode(raw)
		if managed && bad != nil && plan {
			return false, fmt.Errorf("%s: %s: %w", src.path, name, bad)
		}
		for _, f := range files {
			if f == src && o.harness != "" && !slices.Contains(strings.Split(o.harness, ","), f.name) {
				continue
			}
			entry, exists := f.servers[name]
			if !exists && !managed {
				continue
			}
			m, _ := entry.(object)
			got, invalid := f.decode(m)
			state := "ok"
			var fields []string
			switch {
			case !exists:
				state = "missing"
			case invalid != nil:
				state = "invalid"
			case !managed:
				state = "unmanaged"
			case bad != nil:
				state = "unknown"
			case !reflect.DeepEqual(got, want):
				state = "changed"
			}
			if plan {
				if f == src || !managed || state == "ok" {
					continue
				}
				if invalid != nil && exists {
					return false, fmt.Errorf("%s: %s: %w", f.path, name, invalid)
				}
				v := f.merge(m, want)
				fields = changed(m, v)
				if exists && !o.replace && !contains(o.resolve, name) {
					conflict = true
				}
				if err := f.set(name, v); err != nil {
					return false, err
				}
				drift = true
			} else {
				if m["enabled"] == false || m["disabled"] == true {
					if state == "ok" || state == "unmanaged" {
						state = "disabled"
					} else {
						fields = append(fields, "disabled")
					}
				}
				if o.action == "doctor" {
					if state == "missing" || state == "invalid" || state == "changed" {
						drift = true
					}
					if got.Command != "" && state != "disabled" {
						command := got.Command
						if !o.global && !filepath.IsAbs(command) && strings.ContainsRune(command, filepath.Separator) {
							command = filepath.Join(filepath.Dir(src.path), command)
						}
						if resolved, err := exec.LookPath(command); err != nil {
							fields = append(fields, "executable not found")
							drift = true
						} else {
							fields = append(fields, resolved)
						}
					}
				}
			}
			r := record(f, name, state)
			r.Fields = fields
			if o.action == "get" && exists {
				r.Config = redacted(m)
			}
		}
	}
	if conflict && (o.write || o.action == "plan") {
		return true, errors.New("conflicting definitions; review diff and use -replace to resolve")
	}
	return drift, nil
}

func redacted(m object) object {
	v := mcpconfig.Redact(m).(object)
	for _, key := range []string{"args", "url", "httpUrl", "serverUrl"} {
		if _, ok := v[key]; ok {
			v[key] = "REDACTED"
		}
	}
	if a, ok := v["command"].([]any); ok && len(a) > 1 {
		v["command"] = []any{a[0], "REDACTED"}
	}
	return v
}

var reference = regexp.MustCompile(`^\$\{[a-zA-Z_][a-zA-Z0-9_]*\}$`)

func portable(s server) bool {
	for _, arg := range append([]string{s.Command, s.URL}, s.Args...) {
		clean, _ := (ccredact.Redactor{}).String(arg)
		if clean != arg || mcpconfig.Sensitive(arg) || strings.ContainsAny(arg, "@?#=") {
			return false
		}
	}
	for _, m := range []map[string]string{s.Env, s.Headers} {
		for _, v := range m {
			if !reference.MatchString(v) {
				return false
			}
		}
	}
	return true
}
