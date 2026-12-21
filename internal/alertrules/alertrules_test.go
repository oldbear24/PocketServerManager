package alertrules_test

import (
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	validation "github.com/pocketbase/ozzo-validation/v4"
	"github.com/pocketbase/pocketbase/core"

	"github.com/oldbear24/PocketServerManager/internal/alertrules"
	"github.com/oldbear24/PocketServerManager/internal/schema"
	"github.com/oldbear24/PocketServerManager/internal/testutil"
)

func TestKinds(t *testing.T) {
	want := []string{
		"agent_offline", "host_cpu_high", "host_disk_full", "container_restart_loop",
		"certificate_expiring", "certificate_failed", "backup_failed", "dns_provider_failed", "other",
	}
	if !slices.Equal(alertrules.Kinds, want) {
		t.Fatalf("the kinds: %v", alertrules.Kinds)
	}
	if !slices.Equal(alertrules.MetricKinds, []string{"host_cpu_high", "host_disk_full", "container_restart_loop"}) {
		t.Fatalf("the metric kinds: %v", alertrules.MetricKinds)
	}
	for _, kind := range want {
		if !alertrules.IsKind(kind) || alertrules.KindOf(kind) != kind {
			t.Errorf("%s is not a kind of its own", kind)
		}
	}
	if alertrules.IsKind("backup_skipped") || alertrules.IsMetric(alertrules.AgentOffline) || !alertrules.IsMetric(alertrules.HostDiskFull) {
		t.Error("IsKind or IsMetric")
	}
	if alertrules.NotificationFailed != "notification_failed" {
		t.Error("notification_failed's name")
	}
}

func TestDefaults(t *testing.T) {
	for kind, want := range map[string]alertrules.Params{
		alertrules.AgentOffline:         alertrules.NoParams{},
		alertrules.HostCPUHigh:          alertrules.CPUParams{Percent: 90, Minutes: 10},
		alertrules.HostDiskFull:         alertrules.DiskParams{Percent: 85, CriticalPercent: 95},
		alertrules.ContainerRestartLoop: alertrules.RestartParams{Restarts: 3, Minutes: 10},
		alertrules.CertificateExpiring:  alertrules.CertificateParams{Days: 14, CriticalDays: 7},
		alertrules.CertificateFailed:    alertrules.NoParams{},
		alertrules.BackupFailed:         alertrules.NoParams{},
		alertrules.DNSProviderFailed:    alertrules.NoParams{},
		alertrules.Other:                alertrules.NoParams{},
	} {
		if got := alertrules.Defaults(kind); got != want {
			t.Errorf("%s: %#v", kind, got)
		}
		// the defaults pass their own checks
		if got, errs := alertrules.Validate(kind, nil); errs != nil || got != want {
			t.Errorf("%s: %#v, %v", kind, got, errs)
		}
		rule := alertrules.DefaultRule(kind)
		after := time.Duration(0)
		if kind == alertrules.AgentOffline {
			after = 2 * time.Minute
		}
		if !rule.Enabled || rule.Kind != kind || rule.NotifyAfter != after || rule.Params != want || rule.Channels == nil || len(rule.Channels) != 0 {
			t.Errorf("%s's default rule: %#v", kind, rule)
		}
	}
	if alertrules.Defaults("backup_skipped") != nil || alertrules.Defaults("") != nil {
		t.Error("a rule that is no kind has defaults")
	}

	// as alert_rules.params holds them
	for kind, want := range map[string]string{
		alertrules.HostCPUHigh:          `{"percent":90,"minutes":10}`,
		alertrules.HostDiskFull:         `{"percent":85,"critical_percent":95}`,
		alertrules.ContainerRestartLoop: `{"restarts":3,"minutes":10}`,
		alertrules.CertificateExpiring:  `{"days":14,"critical_days":7}`,
		alertrules.Other:                `{}`,
	} {
		if got, err := json.Marshal(alertrules.Defaults(kind)); err != nil || string(got) != want {
			t.Errorf("%s as JSON: %s, %v", kind, got, err)
		}
	}
}

func TestValidate(t *testing.T) {
	for _, tc := range []struct {
		kind, raw string
		want      alertrules.Params
		// the names of the thresholds refused
		refused []string
	}{
		{alertrules.HostCPUHigh, `{}`, alertrules.CPUParams{Percent: 90, Minutes: 10}, nil},
		{alertrules.HostCPUHigh, `null`, alertrules.CPUParams{Percent: 90, Minutes: 10}, nil},
		{alertrules.HostCPUHigh, `{"minutes":3}`, alertrules.CPUParams{Percent: 90, Minutes: 3}, nil},
		{alertrules.HostCPUHigh, `{"percent":50,"minutes":1}`, alertrules.CPUParams{Percent: 50, Minutes: 1}, nil},
		{alertrules.HostCPUHigh, `{"percent":100,"minutes":120}`, alertrules.CPUParams{Percent: 100, Minutes: 120}, nil},
		{alertrules.HostCPUHigh, `{"percent":95.0}`, alertrules.CPUParams{Percent: 95, Minutes: 10}, nil},
		{alertrules.HostCPUHigh, `{"percent":49}`, nil, []string{"percent"}},
		{alertrules.HostCPUHigh, `{"percent":101,"minutes":0}`, nil, []string{"percent", "minutes"}},
		{alertrules.HostCPUHigh, `{"minutes":121}`, nil, []string{"minutes"}},
		{alertrules.HostCPUHigh, `{"percent":90.5}`, nil, []string{"percent"}},
		{alertrules.HostCPUHigh, `{"percent":"90"}`, nil, []string{"percent"}},
		{alertrules.HostCPUHigh, `{"percent":null}`, nil, []string{"percent"}},
		{alertrules.HostCPUHigh, `{"days":3}`, nil, []string{"days"}},
		{alertrules.HostCPUHigh, `[90]`, nil, []string{"params"}},
		{alertrules.HostCPUHigh, `90`, nil, []string{"params"}},

		{alertrules.HostDiskFull, `{"percent":50,"critical_percent":51}`, alertrules.DiskParams{Percent: 50, CriticalPercent: 51}, nil},
		{alertrules.HostDiskFull, `{"percent":99,"critical_percent":100}`, alertrules.DiskParams{Percent: 99, CriticalPercent: 100}, nil},
		{alertrules.HostDiskFull, `{"percent":90}`, alertrules.DiskParams{Percent: 90, CriticalPercent: 95}, nil},
		// critical must be above the warning
		{alertrules.HostDiskFull, `{"percent":95}`, nil, []string{"critical_percent"}},
		{alertrules.HostDiskFull, `{"percent":80,"critical_percent":80}`, nil, []string{"critical_percent"}},
		{alertrules.HostDiskFull, `{"critical_percent":101}`, nil, []string{"critical_percent"}},
		{alertrules.HostDiskFull, `{"percent":49}`, nil, []string{"percent"}},
		{alertrules.HostDiskFull, `{"percent":100,"critical_percent":100}`, nil, []string{"percent"}},

		{alertrules.ContainerRestartLoop, `{"restarts":2,"minutes":1}`, alertrules.RestartParams{Restarts: 2, Minutes: 1}, nil},
		{alertrules.ContainerRestartLoop, `{"restarts":100,"minutes":120}`, alertrules.RestartParams{Restarts: 100, Minutes: 120}, nil},
		{alertrules.ContainerRestartLoop, `{"restarts":1}`, nil, []string{"restarts"}},
		{alertrules.ContainerRestartLoop, `{"restarts":101,"minutes":121}`, nil, []string{"restarts", "minutes"}},

		{alertrules.CertificateExpiring, `{"days":3,"critical_days":1}`, alertrules.CertificateParams{Days: 3, CriticalDays: 1}, nil},
		{alertrules.CertificateExpiring, `{"days":30}`, alertrules.CertificateParams{Days: 30, CriticalDays: 7}, nil},
		{alertrules.CertificateExpiring, `{"days":1,"critical_days":0}`, alertrules.CertificateParams{Days: 1, CriticalDays: 0}, nil},
		{alertrules.CertificateExpiring, `{"days":60,"critical_days":59}`, alertrules.CertificateParams{Days: 60, CriticalDays: 59}, nil},
		// critical must be fewer days
		{alertrules.CertificateExpiring, `{"days":5}`, nil, []string{"critical_days"}},
		{alertrules.CertificateExpiring, `{"days":61}`, nil, []string{"days"}},
		{alertrules.CertificateExpiring, `{"days":0,"critical_days":0}`, nil, []string{"days"}},
		{alertrules.CertificateExpiring, `{"critical_days":-1}`, nil, []string{"critical_days"}},

		{alertrules.AgentOffline, `{}`, alertrules.NoParams{}, nil},
		{alertrules.AgentOffline, `{"seconds":30}`, nil, []string{"seconds"}},
		{alertrules.BackupFailed, `{"percent":90}`, nil, []string{"percent"}},
		{alertrules.Other, ``, alertrules.NoParams{}, nil},

		{"backup_skipped", `{}`, nil, []string{"kind"}},
	} {
		got, errs := alertrules.Validate(tc.kind, []byte(tc.raw))
		refused := slices.Sorted(maps.Keys(errs))
		slices.Sort(tc.refused)
		if got != tc.want || !slices.Equal(refused, tc.refused) {
			t.Errorf("%s %s: %#v, %v; want %#v refusing %v", tc.kind, tc.raw, got, errs, tc.want, tc.refused)
		}
		for name, err := range errs {
			var verr validation.Error
			if !asValidation(err, &verr) || verr.Message() == "" {
				t.Errorf("%s %s: %s is no validation error: %v", tc.kind, tc.raw, name, err)
			}
		}
	}

	// the range says its bounds
	_, errs := alertrules.Validate(alertrules.HostDiskFull, []byte(`{"percent":90,"critical_percent":90}`))
	if errs["critical_percent"] == nil || errs["critical_percent"].Error() != "Must be a whole number from 91 to 100." {
		t.Errorf("the range: %v", errs)
	}
}

func asValidation(err error, target *validation.Error) bool {
	return errors.As(err, target)
}

func TestValidateOverKeepsWhatIsNotSent(t *testing.T) {
	current := alertrules.CPUParams{Percent: 75, Minutes: 30}
	got, errs := alertrules.ValidateOver(alertrules.HostCPUHigh, current, []byte(`{"minutes":3}`))
	if errs != nil || got != (alertrules.CPUParams{Percent: 75, Minutes: 3}) {
		t.Fatalf("%#v, %v", got, errs)
	}
	// a base of another kind counts as the defaults
	got, errs = alertrules.ValidateOver(alertrules.HostCPUHigh, alertrules.DiskParams{Percent: 60, CriticalPercent: 70}, []byte(`{"minutes":3}`))
	if errs != nil || got != (alertrules.CPUParams{Percent: 90, Minutes: 3}) {
		t.Fatalf("over another kind: %#v, %v", got, errs)
	}
	// the base's values are checked as those sent
	_, errs = alertrules.ValidateOver(alertrules.CertificateExpiring, alertrules.CertificateParams{Days: 14, CriticalDays: 7}, []byte(`{"days":5}`))
	if errs["critical_days"] == nil {
		t.Fatalf("a base the change makes invalid: %v", errs)
	}
}

func TestRuleAccessors(t *testing.T) {
	rule := alertrules.Rule{Kind: alertrules.HostCPUHigh, Params: alertrules.CPUParams{Percent: 60, Minutes: 2}, Channels: []string{"c1"}}
	if rule.CPU() != (alertrules.CPUParams{Percent: 60, Minutes: 2}) || rule.Disk() != alertrules.Defaults(alertrules.HostDiskFull) ||
		rule.Restarts() != alertrules.Defaults(alertrules.ContainerRestartLoop) || rule.Certificate() != alertrules.Defaults(alertrules.CertificateExpiring) {
		t.Fatalf("accessors of a CPU rule: %#v", rule)
	}
	if !rule.HasChannel("c1") || rule.HasChannel("c2") {
		t.Fatal("HasChannel")
	}
	empty := alertrules.Rule{}
	if empty.CPU() != alertrules.Defaults(alertrules.HostCPUHigh) {
		t.Fatal("a rule without params")
	}
}

// ruleRecord is a kind's alert_rules record, as the migration seeds one per
// kind.
func ruleRecord(t *testing.T, app core.App, kind string) *core.Record {
	t.Helper()
	record, err := app.FindFirstRecordByData(schema.AlertRules, "kind", kind)
	if err != nil {
		t.Fatal(err)
	}
	return record
}

func TestLoad(t *testing.T) {
	app := testutil.NewApp(t)
	t.Cleanup(app.Cleanup)

	// the migration made the collection with these kinds and limits, and
	// seeded each kind's default rule
	collection, err := app.FindCollectionByNameOrId(schema.AlertRules)
	if err != nil {
		t.Fatal(err)
	}
	if field, ok := collection.Fields.GetByName("kind").(*core.SelectField); !ok || !slices.Equal(field.Values, alertrules.Kinds) {
		t.Fatalf("alert_rules.kind takes %#v", collection.Fields.GetByName("kind"))
	}
	if field, ok := collection.Fields.GetByName("notify_after_s").(*core.NumberField); !ok || field.Max == nil ||
		*field.Max != alertrules.MaxNotifyAfter.Seconds() {
		t.Fatalf("alert_rules.notify_after_s takes %#v", collection.Fields.GetByName("notify_after_s"))
	}
	rules, err := alertrules.LoadAll(app)
	if err != nil {
		t.Fatal(err)
	}
	if len(rules) != len(alertrules.Kinds) {
		t.Fatalf("%d rules", len(rules))
	}
	for _, kind := range alertrules.Kinds {
		rule, err := alertrules.Load(app, kind)
		if err != nil {
			t.Fatal(err)
		}
		want := alertrules.DefaultRule(kind)
		want.ID = ruleRecord(t, app, kind).Id
		if rule.ID == "" || rule.ID != want.ID || rule.Kind != kind || !rule.Enabled || rule.NotifyAfter != want.NotifyAfter ||
			rule.Params != want.Params || len(rule.Channels) != 0 || rule.Channels == nil {
			t.Errorf("%s: %#v", kind, rule)
		}
		if all := rules[kind]; all.ID != rule.ID || all.Params != rule.Params || all.NotifyAfter != rule.NotifyAfter {
			t.Errorf("%s from LoadAll: %#v", kind, all)
		}
	}

	// what an admin set
	channels, err := app.FindCollectionByNameOrId(schema.NotificationChannels)
	if err != nil {
		t.Fatal(err)
	}
	channel := core.NewRecord(channels)
	channel.Load(map[string]any{"name": "phone", "kind": schema.ChannelNtfy})
	if err := app.Save(channel); err != nil {
		t.Fatal(err)
	}
	cpu := ruleRecord(t, app, alertrules.HostCPUHigh)
	cpu.Load(map[string]any{"enabled": false, "notify_after_s": 300, "params": map[string]any{"percent": 70, "minutes": 3},
		"channels": []string{channel.Id}})
	if err := app.Save(cpu); err != nil {
		t.Fatal(err)
	}
	rule, err := alertrules.Load(app, alertrules.HostCPUHigh)
	if err != nil || rule.Enabled || rule.NotifyAfter != 5*time.Minute || rule.CPU() != (alertrules.CPUParams{Percent: 70, Minutes: 3}) ||
		!slices.Equal(rule.Channels, []string{channel.Id}) {
		t.Fatalf("the CPU rule: %#v, %v", rule, err)
	}

	// thresholds that are not valid fall back to the defaults
	disk := ruleRecord(t, app, alertrules.HostDiskFull)
	disk.Set("params", map[string]any{"percent": 99, "critical_percent": 20})
	if err := app.Save(disk); err != nil {
		t.Fatal(err)
	}
	expiring := ruleRecord(t, app, alertrules.CertificateExpiring)
	expiring.Set("params", "not json")
	if err := app.Save(expiring); err != nil {
		t.Fatal(err)
	}
	for kind, want := range map[string]alertrules.Params{
		alertrules.HostDiskFull:        alertrules.Defaults(alertrules.HostDiskFull),
		alertrules.CertificateExpiring: alertrules.Defaults(alertrules.CertificateExpiring),
	} {
		rule, err := alertrules.Load(app, kind)
		if err != nil || rule.Params != want || rule.ID == "" {
			t.Errorf("%s: %#v, %v", kind, rule, err)
		}
	}

	// a missing record is the kind's default
	if err := app.Delete(ruleRecord(t, app, alertrules.ContainerRestartLoop)); err != nil {
		t.Fatal(err)
	}
	rule, err = alertrules.Load(app, alertrules.ContainerRestartLoop)
	if err != nil || rule.ID != "" || !rule.Enabled || rule.Params != alertrules.Defaults(alertrules.ContainerRestartLoop) {
		t.Fatalf("a missing rule: %#v, %v", rule, err)
	}
	rules, err = alertrules.LoadAll(app)
	if err != nil || rules[alertrules.ContainerRestartLoop].ID != "" || rules[alertrules.HostCPUHigh].Enabled {
		t.Fatalf("LoadAll: %#v, %v", rules, err)
	}

	if _, err := alertrules.Load(app, "backup_skipped"); err == nil {
		t.Fatal("a rule that is no kind loads")
	}
}

// kindOf is the kind each rule the panel raises belongs to. A rule the
// panel raises that is not here fails TestEveryRuleRaisedHasAKind: say its
// kind here, and in KindOf when it is not other.
var kindOf = map[string]string{
	"agent_offline":                  alertrules.AgentOffline,
	"host_cpu_high":                  alertrules.HostCPUHigh,
	"host_disk_full":                 alertrules.HostDiskFull,
	"container_restart_loop":         alertrules.ContainerRestartLoop,
	"certificate_expiring":           alertrules.CertificateExpiring,
	"certificate_failed":             alertrules.CertificateFailed,
	"backup_failed":                  alertrules.BackupFailed,
	"backup_skipped":                 alertrules.BackupFailed,
	"backup_retention":               alertrules.BackupFailed,
	"dns_provider_failed":            alertrules.DNSProviderFailed,
	"audit_integrity":                alertrules.Other,
	"recovery_kit":                   alertrules.Other,
	"panel_backup":                   alertrules.Other,
	"panel_restored":                 alertrules.Other,
	"backup_check_failed":            alertrules.Other,
	"backup_check_unverified":        alertrules.Other,
	"backup_restore":                 alertrules.Other,
	"backup_restore_test_failed":     alertrules.Other,
	"backup_restore_test_unverified": alertrules.Other,
	"db_temporary_left":              alertrules.Other,
	"notification_failed":            alertrules.Other,
}

func TestKindOf(t *testing.T) {
	for rule, kind := range kindOf {
		if got := alertrules.KindOf(rule); got != kind {
			t.Errorf("KindOf(%q) = %q, not %q", rule, got, kind)
		}
	}
	for _, rule := range []string{"", "something_new", "other"} {
		if got := alertrules.KindOf(rule); got != alertrules.Other {
			t.Errorf("KindOf(%q) = %q", rule, got)
		}
	}
}

// TestEveryRuleRaisedHasAKind goes through the repository's Go code for
// the rules of the alerts it raises: the rule given to events.RaiseAlert or
// to events.Raise's Alert, a string or a constant, and every string constant
// whose name says it is a rule (alert…, Alert…, rule…), as several calls
// pass a rule through a variable. Each must be in kindOf, so that a new rule
// is given its kind on purpose, not other by chance.
func TestEveryRuleRaisedHasAKind(t *testing.T) {
	root := filepath.Join("..", "..")
	fset := token.NewFileSet()
	files := []*ast.File{}
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			switch entry.Name() {
			case ".git", "node_modules", "web", "gen", "docs":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		files = append(files, file)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// the string constants, by package and name
	constants := map[string]string{}
	named := map[string]string{}
	for _, file := range files {
		pkg := file.Name.Name
		for _, decl := range file.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok || gen.Tok != token.CONST {
				continue
			}
			for _, spec := range gen.Specs {
				value, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				for i, name := range value.Names {
					if i >= len(value.Values) {
						continue
					}
					literal, ok := value.Values[i].(*ast.BasicLit)
					if !ok || literal.Kind != token.STRING {
						continue
					}
					text, err := strconv.Unquote(literal.Value)
					if err != nil {
						t.Fatal(err)
					}
					constants[pkg+"."+name.Name] = text
					lower := strings.ToLower(name.Name)
					// schema's collection and status names, and the
					// migrations' index names, are no rules
					if pkg != "schema" && pkg != "migrations" && (strings.HasPrefix(lower, "alert") || strings.HasPrefix(lower, "rule")) {
						named[pkg+"."+name.Name] = text
					}
				}
			}
		}
	}

	// the rules given to RaiseAlert and Raise
	raised := map[string]string{}
	unresolved := 0
	for _, file := range files {
		pkg := file.Name.Name
		imports := map[string]string{}
		for _, spec := range file.Imports {
			path, _ := strconv.Unquote(spec.Path.Value)
			name := path[strings.LastIndex(path, "/")+1:]
			alias := name
			if spec.Name != nil {
				alias = spec.Name.Name
			}
			imports[alias] = name
		}
		resolve := func(expr ast.Expr) (string, bool) {
			switch e := expr.(type) {
			case *ast.BasicLit:
				text, err := strconv.Unquote(e.Value)
				return text, err == nil
			case *ast.Ident:
				text, ok := constants[pkg+"."+e.Name]
				return text, ok
			case *ast.SelectorExpr:
				if x, ok := e.X.(*ast.Ident); ok {
					text, ok := constants[imports[x.Name]+"."+e.Sel.Name]
					return text, ok
				}
			}
			return "", false
		}
		where := func(node ast.Node) string { return fset.Position(node.Pos()).String() }
		ast.Inspect(file, func(node ast.Node) bool {
			switch n := node.(type) {
			case *ast.CallExpr:
				name := ""
				switch fun := n.Fun.(type) {
				case *ast.SelectorExpr:
					name = fun.Sel.Name
				case *ast.Ident:
					name = fun.Name
				}
				if name == "RaiseAlert" && len(n.Args) == 6 {
					if rule, ok := resolve(n.Args[1]); ok {
						raised[where(n)] = rule
					} else {
						unresolved++
					}
				}
			case *ast.CompositeLit:
				typeName := ""
				switch typ := n.Type.(type) {
				case *ast.SelectorExpr:
					typeName = typ.Sel.Name
				case *ast.Ident:
					typeName = typ.Name
				}
				if typeName != "Alert" {
					return true
				}
				for _, element := range n.Elts {
					field, ok := element.(*ast.KeyValueExpr)
					if !ok {
						continue
					}
					if key, ok := field.Key.(*ast.Ident); ok && key.Name == "Rule" {
						if rule, ok := resolve(field.Value); ok {
							raised[where(n)] = rule
						} else {
							unresolved++
						}
					}
				}
			}
			return true
		})
	}

	// the walk found the code: the gateway's agent_offline and the audit's
	// literal at least
	if !slices.Contains(slices.Collect(maps.Values(raised)), "agent_offline") ||
		!slices.Contains(slices.Collect(maps.Values(raised)), "audit_integrity") ||
		named["panel.alertBackupFailed"] != "backup_failed" {
		t.Fatalf("the walk found too little: %v, %v", raised, named)
	}
	// the others pass a rule through a variable, whose constants named
	// covers
	t.Logf("%d rules raised as strings or constants, %d through variables, %d constants named as rules",
		len(raised), unresolved, len(named))

	for where, rule := range raised {
		if _, ok := kindOf[rule]; !ok {
			t.Errorf("%s raises %q, whose kind kindOf does not say", where, rule)
		}
	}
	for name, rule := range named {
		if _, ok := kindOf[rule]; !ok {
			t.Errorf("the constant %s is the rule %q, whose kind kindOf does not say", name, rule)
		}
	}
}
