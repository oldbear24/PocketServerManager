package panel

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/pocketbase/pocketbase/core"

	"github.com/oldbear24/PocketServerManager/internal/schema"
	"github.com/oldbear24/PocketServerManager/internal/testutil"
)

// roleSet says which roles may do something: anonymous, viewer, operator, admin.
type roleSet struct{ anon, viewer, operator, admin bool }

var (
	everyone   = roleSet{false, true, true, true} // every signed-in role
	operators  = roleSet{false, false, true, true}
	adminsOnly = roleSet{false, false, false, true}
	nobody     = roleSet{}
)

func (r roleSet) allows(role string) bool {
	switch role {
	case "":
		return r.anon
	case schema.RoleViewer:
		return r.viewer
	case schema.RoleOperator:
		return r.operator
	case schema.RoleAdmin:
		return r.admin
	}
	return false
}

// TestAPIRules covers the permission matrix of the collections' API rules.
func TestAPIRules(t *testing.T) {
	_, app, handler := newTestPanel(t)

	tokens := map[string]string{"": ""}
	for _, role := range []string{schema.RoleViewer, schema.RoleOperator, schema.RoleAdmin} {
		_, token := testutil.NewUser(t, app, role+"@example.com", role)
		tokens[role] = token
	}

	host := testutil.NewHost(t, app, "rules-host")
	stack := saveRecord(t, app, schema.Stacks, map[string]any{"host": host.Id, "name": "rules-stack"})
	edgeHost := testutil.NewHost(t, app, "rules-edge")
	edgeHost.Set("roles", []string{schema.HostRoleEdge})
	if err := app.Save(edgeHost); err != nil {
		t.Fatal(err)
	}
	domain := func(name string) map[string]any {
		return map[string]any{"hostname": name + ".example.com", "host": edgeHost.Id, "target_kind": schema.TargetRedirect, "redirect_to": "https://example.org"}
	}
	settings, err := app.FindRecordsByFilter(schema.Settings, "", "", 1, 0)
	if err != nil {
		t.Fatal(err)
	}

	records := map[string]*core.Record{
		schema.Hosts:             host,
		schema.RevokedCerts:      saveRecord(t, app, schema.RevokedCerts, map[string]any{"serial": "abc"}),
		schema.EnrollmentTokens:  saveRecord(t, app, schema.EnrollmentTokens, map[string]any{"token_hash": "x", "name": "n", "expires_at": "2030-01-01 00:00:00.000Z"}),
		schema.Commands:          saveRecord(t, app, schema.Commands, map[string]any{"type": "agent.restart", "host": host.Id, "status": schema.CommandSucceeded}),
		schema.Events:            saveRecord(t, app, schema.Events, map[string]any{"kind": "test", "host": host.Id}),
		schema.Alerts:            saveRecord(t, app, schema.Alerts, map[string]any{"rule": "r", "target": "t", "host": host.Id}),
		schema.Stacks:            stack,
		schema.StackRevisions:    saveRecord(t, app, schema.StackRevisions, map[string]any{"stack": stack.Id, "number": 1}),
		schema.Containers:        saveRecord(t, app, schema.Containers, map[string]any{"host": host.Id, "docker_id": "c1"}),
		schema.Volumes:           saveRecord(t, app, schema.Volumes, map[string]any{"host": host.Id, "name": "v1"}),
		schema.Networks:          saveRecord(t, app, schema.Networks, map[string]any{"host": host.Id, "name": "n1"}),
		schema.Settings:          settings[0],
		schema.DiagnosticBundles: saveRecord(t, app, schema.DiagnosticBundles, map[string]any{"host": host.Id}),
		schema.InternalCA:        saveRecord(t, app, schema.InternalCA, map[string]any{"root_cert": "x"}),
		schema.Domains:           saveRecord(t, app, schema.Domains, domain("rules")),
		schema.Certificates:      saveRecord(t, app, schema.Certificates, map[string]any{"names": []string{"rules.example.com"}, "key_pem": "secret"}),
		schema.BackupTargets: saveRecord(t, app, schema.BackupTargets, map[string]any{"name": "rules", "kind": "local", "host": host.Id,
			"config": map[string]any{"path": "/srv/backups"}, "credentials": "sealed", "repo_password": "sealed"}),
	}
	job := saveRecord(t, app, schema.BackupJobs, map[string]any{"name": "rules", "host": host.Id, "source_kind": schema.SourceVolume,
		"source": "rules_data", "targets": []string{records[schema.BackupTargets].Id}, "schedule": "@daily", "origin": schema.JobManual})
	restore := map[string]any{"job": job.Id, "target": records[schema.BackupTargets].Id, "host": host.Id,
		"snapshot_id": strings.Repeat("a", 64), "mode": schema.RestorePath, "path": "/srv/restored", "status": schema.RestorePreviewed}
	records[schema.BackupRestores] = saveRecord(t, app, schema.BackupRestores, restore)
	restoreBody, err := json.Marshal(restore)
	if err != nil {
		t.Fatal(err)
	}
	check := map[string]any{"target": records[schema.BackupTargets].Id, "host": host.Id, "kind": schema.CheckIntegrity,
		"trigger": schema.RunManual, "status": schema.CheckOK, "subset": "1/20"}
	records[schema.BackupChecks] = saveRecord(t, app, schema.BackupChecks, check)
	checkBody, err := json.Marshal(check)
	if err != nil {
		t.Fatal(err)
	}
	// #34: the rules are seeded, one per kind; channels and deliveries are
	// the panel's to write
	records[schema.AlertRules], err = app.FindFirstRecordByData(schema.AlertRules, "kind", "host_cpu_high")
	if err != nil {
		t.Fatal(err)
	}
	records[schema.NotificationChannels] = saveRecord(t, app, schema.NotificationChannels, map[string]any{"name": "rules",
		"kind": schema.ChannelWebhook, "enabled": true, "config": `{"url":"https://hooks.example.com/x","secret":"s"}`})
	records[schema.AlertDeliveries] = saveRecord(t, app, schema.AlertDeliveries, map[string]any{"alert": records[schema.Alerts].Id,
		"channel": records[schema.NotificationChannels].Id, "event": schema.DeliveryOpened, "status": schema.DeliverySent})

	// bodies that would be valid, so a create can only fail because of the rule
	bodies := map[string]string{
		schema.Commands: fmt.Sprintf(`{"type":"container.start","host":%q,"payload":{"docker_id":"x"}}`, host.Id),
		schema.Stacks:   fmt.Sprintf(`{"host":%q,"name":"created-%%s"}`, host.Id),
		schema.Domains:  fmt.Sprintf(`{"hostname":"created-%%s.example.com","host":%q,"target_kind":"redirect","redirect_to":"https://example.org"}`, edgeHost.Id),
		// certificates come in through the panel's upload route only
		schema.Certificates: `{"names":["x.example.com"]}`,
		// targets, through the panel's route, which checks them with restic
		schema.BackupTargets: fmt.Sprintf(`{"name":"created-%%s","kind":"local","host":%q}`, host.Id),
		// restores, through the panel's routes, which preview them first and
		// give the target's secrets only to what someone confirmed (#30)
		schema.BackupRestores: string(restoreBody),
		// checks, through the panel's schedule and its route, which give the
		// target's secrets to the target's own server (#31)
		schema.BackupChecks: string(checkBody),
	}

	matrix := []struct {
		collection                string
		read, create, update, del roleSet
	}{
		{schema.Hosts, everyone, nobody, adminsOnly, adminsOnly},
		{schema.RevokedCerts, adminsOnly, nobody, nobody, nobody},
		{schema.EnrollmentTokens, adminsOnly, nobody, nobody, adminsOnly},
		{schema.Commands, everyone, operators, nobody, nobody},
		{schema.Events, everyone, nobody, nobody, nobody},
		{schema.Alerts, everyone, nobody, nobody, nobody},
		{schema.Stacks, everyone, operators, operators, operators},
		{schema.StackRevisions, everyone, nobody, nobody, nobody},
		{schema.Containers, everyone, nobody, nobody, nobody},
		{schema.Volumes, everyone, nobody, nobody, nobody},
		{schema.Networks, everyone, nobody, nobody, nobody},
		{schema.Settings, everyone, nobody, adminsOnly, nobody},
		{schema.DiagnosticBundles, adminsOnly, nobody, nobody, adminsOnly},
		{schema.InternalCA, nobody, nobody, nobody, nobody},
		{schema.Domains, everyone, operators, operators, operators},
		{schema.Certificates, everyone, nobody, nobody, nobody},
		{schema.BackupTargets, everyone, nobody, nobody, nobody},
		// they name folders of the servers: viewers see no restore
		{schema.BackupRestores, operators, nobody, nobody, nobody},
		// viewers see what the checks found, as they see the runs
		{schema.BackupChecks, everyone, nobody, nobody, nobody},
		// thresholds are no secret; the panel's route changes them (#34)
		{schema.AlertRules, everyone, nobody, nobody, nobody},
		// where notifications go, and what was sent: admins only, written
		// through the panel's routes and its dispatcher (#34)
		{schema.NotificationChannels, adminsOnly, nobody, nobody, nobody},
		{schema.AlertDeliveries, adminsOnly, nobody, nobody, nobody},
	}

	for _, row := range matrix {
		record := records[row.collection]
		base := "/api/collections/" + row.collection + "/records"

		for role, token := range tokens {
			t.Run(row.collection+"/"+roleName(role), func(t *testing.T) {
				// a list with a failing rule answers 200 with no items, a view 404
				status, body := testutil.Do(t, handler, testutil.Request{Method: "GET", URL: base, Token: token})
				got := status == http.StatusOK && !strings.Contains(body, `"totalItems":0`)
				if got != row.read.allows(role) {
					t.Errorf("list: status %d, body %.120s", status, body)
				}

				status, _ = testutil.Do(t, handler, testutil.Request{Method: "GET", URL: base + "/" + record.Id, Token: token})
				if (status == http.StatusOK) != row.read.allows(role) {
					t.Errorf("view: status %d", status)
				}

				body = bodies[row.collection]
				if strings.Contains(body, "%s") {
					body = fmt.Sprintf(body, roleName(role))
				}
				if body == "" {
					body = "{}"
				}
				status, response := testutil.Do(t, handler, testutil.Request{Method: "POST", URL: base, Token: token, Body: body})
				if allowed := row.create.allows(role); allowed != (status == http.StatusOK) {
					t.Errorf("create: status %d, body %.200s", status, response)
				}

				// an empty update changes nothing; only the rule can refuse it
				status, _ = testutil.Do(t, handler, testutil.Request{Method: "PATCH", URL: base + "/" + record.Id, Token: token, Body: "{}"})
				if (status == http.StatusOK) != row.update.allows(role) {
					t.Errorf("update: status %d", status)
				}
			})
		}

		// deleting last, on a throwaway record of the collections that allow it
		if row.del != nobody {
			for role, token := range tokens {
				fields := map[string]any{
					"host": host.Id, "name": "del-" + roleName(role),
					"token_hash": "hash-" + roleName(role), "expires_at": "2030-01-01 00:00:00.000Z",
				}
				if row.collection == schema.Domains {
					fields = domain("del-" + roleName(role))
				}
				target := saveRecord(t, app, row.collection, fields)
				status, _ := testutil.Do(t, handler, testutil.Request{Method: "DELETE", URL: base + "/" + target.Id, Token: token})
				if (status == http.StatusNoContent) != row.del.allows(role) {
					t.Errorf("%s delete as %s: status %d", row.collection, roleName(role), status)
				}
			}
		} else {
			for role, token := range tokens {
				status, _ := testutil.Do(t, handler, testutil.Request{Method: "DELETE", URL: base + "/" + record.Id, Token: token})
				if status == http.StatusNoContent {
					t.Errorf("%s delete as %s must be refused", row.collection, roleName(role))
				}
			}
		}
	}
}

func TestUsersRules(t *testing.T) {
	_, app, handler := newTestPanel(t)

	viewer, viewerToken := testutil.NewUser(t, app, "viewer@example.com", schema.RoleViewer)
	operator, _ := testutil.NewUser(t, app, "operator@example.com", schema.RoleOperator)
	_, adminToken := testutil.NewUser(t, app, "admin@example.com", schema.RoleAdmin)

	base := "/api/collections/users/records"
	signUp := `{"email":"new@example.com","password":"correct horse battery","passwordConfirm":"correct horse battery","role":"viewer"}`

	// there is no public sign-up
	if status, _ := testutil.Do(t, handler, testutil.Request{Method: "POST", URL: base, Body: signUp}); status == http.StatusOK {
		t.Error("anonymous sign-up must be refused")
	}
	if status, _ := testutil.Do(t, handler, testutil.Request{Method: "POST", URL: base, Token: viewerToken, Body: signUp}); status == http.StatusOK {
		t.Error("a viewer must not create users")
	}
	if status, body := testutil.Do(t, handler, testutil.Request{Method: "POST", URL: base, Token: adminToken, Body: signUp}); status != http.StatusOK {
		t.Errorf("an admin must create users: %d %s", status, body)
	}

	// nobody can raise their own role
	if status, _ := testutil.Do(t, handler, testutil.Request{Method: "PATCH", URL: base + "/" + viewer.Id, Token: viewerToken, Body: `{"role":"admin"}`}); status == http.StatusOK {
		t.Error("a viewer must not change their own role")
	}
	if status, body := testutil.Do(t, handler, testutil.Request{Method: "PATCH", URL: base + "/" + viewer.Id, Token: viewerToken, Body: `{"name":"V"}`}); status != http.StatusOK {
		t.Errorf("a viewer may change their own name: %d %s", status, body)
	}
	if status, _ := testutil.Do(t, handler, testutil.Request{Method: "PATCH", URL: base + "/" + operator.Id, Token: viewerToken, Body: `{"name":"X"}`}); status == http.StatusOK {
		t.Error("a viewer must not change someone else")
	}
	if status, body := testutil.Do(t, handler, testutil.Request{Method: "PATCH", URL: base + "/" + viewer.Id, Token: adminToken, Body: `{"role":"operator"}`}); status != http.StatusOK {
		t.Errorf("an admin may change a role: %d %s", status, body)
	}

	// users only see themselves, admins see everyone
	_, body := testutil.Do(t, handler, testutil.Request{Method: "GET", URL: base, Token: viewerToken})
	if !strings.Contains(body, `"totalItems":1`) {
		t.Errorf("a viewer must see only themselves: %.200s", body)
	}
	_, body = testutil.Do(t, handler, testutil.Request{Method: "GET", URL: base, Token: adminToken})
	if !strings.Contains(body, `"totalItems":4`) {
		t.Errorf("an admin must see everyone: %.200s", body)
	}
}

func roleName(role string) string {
	if role == "" {
		return "anonymous"
	}
	return role
}

func saveRecord(t *testing.T, app core.App, name string, fields map[string]any) *core.Record {
	t.Helper()

	collection, err := app.FindCollectionByNameOrId(name)
	if err != nil {
		t.Fatal(err)
	}

	record := core.NewRecord(collection)
	for key, value := range fields {
		if collection.Fields.GetByName(key) != nil {
			record.Set(key, value)
		}
	}
	if err := app.Save(record); err != nil {
		t.Fatalf("%s: %v", name, err)
	}

	return record
}
