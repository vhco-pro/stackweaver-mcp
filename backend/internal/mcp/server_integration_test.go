// Copyright (c) 2026 VH & Co BV. Licensed under the Business Source License 1.1. See LICENSE for details.

//go:build integration

// The MCP server against the real API router (#1387): every tool over seeded data (AC-01), another
// organization's data (AC-03), revocation and expiry (AC-04) and a canary in every structured field
// that can hold a secret (AC-05). The router runs on an httptest TLS server over a throwaway
// database; the MCP host is an in-memory client session.
//
//	TEST_DATABASE_URL=... go test -tags integration ./internal/mcp/ -run TestMCPServerAgainstTheAPI

package mcp

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	apiroutes "github.com/michielvha/stackweaver/backend/internal/api/routes"
	v2routes "github.com/michielvha/stackweaver/backend/internal/api/v2/routes"
	"github.com/michielvha/stackweaver/backend/internal/apiclient"
	"github.com/michielvha/stackweaver/backend/internal/services/apikey"
	"github.com/michielvha/stackweaver/backend/internal/services/auth"
	"github.com/michielvha/stackweaver/core/dbtest"
	"github.com/michielvha/stackweaver/core/dbtest/testschema"
	"github.com/michielvha/stackweaver/core/models"
	"github.com/michielvha/stackweaver/core/queue"
	"github.com/michielvha/stackweaver/core/repository"
	"github.com/michielvha/stackweaver/core/services/ansible"
	"github.com/michielvha/stackweaver/core/storage"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

const (
	apiCanary      = "SWCANARY-api-5c1e"
	orgBMarker     = "orgb-marker-9d2"
	jobEvents      = 10050
	finalMarker    = "PLAY RECAP mcp-final-marker"
	censorMarker   = "output hidden because no_log is set"
	executorNotice = "The job signs in to the cloud as the workspace."
	logBeginning   = "Beginning of the run.\n"
	logEnding      = "Plan completed.\n"
)

type apiFixture struct {
	t               *testing.T
	db              *gorm.DB
	server          *httptest.Server
	requests        []string
	requestsMu      sync.Mutex
	keys            *apikey.Service
	owner           models.User
	ownerToken      string
	orgA, orgB      models.Organization
	teamA           models.Team
	wsA             []models.Workspace
	runA            models.Run
	applyRun        models.Run
	wsOtherProject  models.Workspace
	runOtherProject models.Run
	invA            models.AnsibleInventory
	hostA           models.AnsibleInventoryHost
	jobA            models.AnsibleJob
	wsB             models.Workspace
	runB            models.Run
	invB            models.AnsibleInventory
	jobB            models.AnsibleJob
}

func mustCreate(t *testing.T, db *gorm.DB, rows ...any) {
	t.Helper()
	for _, row := range rows {
		if err := db.Create(row).Error; err != nil {
			t.Fatalf("seed %T: %v", row, err)
		}
	}
}

// planWithChanges is a stored plan with n resource changes and two output changes, every value the
// canary.
func planWithChanges(n int) models.PlanOutput {
	changes := make([]any, 0, n)
	for i := range n {
		changes = append(changes, map[string]any{
			"address": fmt.Sprintf("terraform_data.r[%d]", i), "name": "r", "type": "terraform_data", "mode": "managed",
			"change": map[string]any{"actions": []any{"create"}, "after": map[string]any{"input": apiCanary}},
		})
	}
	return models.PlanOutput{
		"format_version":   "1.2",
		"variables":        map[string]any{"password": map[string]any{"value": apiCanary}},
		"resource_changes": changes,
		"output_changes": map[string]any{
			"secret": map[string]any{"actions": []any{"create"}, "after": apiCanary},
			"plain":  map[string]any{"actions": []any{"update"}, "after": apiCanary},
		},
		"AddCount": float64(n), "ChangeCount": float64(0), "DestroyCount": float64(0), "OutputChangeCount": float64(2),
	}
}

func seedOrganization(t *testing.T, db *gorm.DB, owner models.User, name string) (models.Organization, models.Project) {
	t.Helper()
	org := models.Organization{ID: uuid.New(), Name: name}
	project := models.Project{ID: uuid.New(), OrganizationID: org.ID, Name: name + "-project"}
	owners := models.Team{ID: uuid.New(), OrganizationID: org.ID, Name: "owners"}
	mustCreate(t, db, &org, &project, &owners,
		&models.OrganizationMember{OrganizationID: org.ID, UserID: owner.ID},
		&models.TeamMember{TeamID: owners.ID, UserID: owner.ID})
	return org, project
}

func setupAPIFixture(t *testing.T) *apiFixture {
	t.Helper()
	t.Setenv("DEV_INSECURE_KEY", "1")
	t.Setenv("RATE_LIMIT_RPS", "100000")
	t.Setenv("RATE_LIMIT_BURST", "100000")
	db := dbtest.Throwaway(t, "sw_mcp_server_", &gorm.Config{})
	if err := testschema.Ensure(db); err != nil {
		t.Fatal(err)
	}
	f := &apiFixture{t: t, db: db}
	f.owner = models.User{ID: uuid.New(), ZitadelSubject: "mcp-owner", Email: "mcp-owner@test.example"}
	mustCreate(t, db, &f.owner)

	var projA, projB models.Project
	f.orgA, projA = seedOrganization(t, db, f.owner, "mcp-org-a-"+uuid.NewString()[:6])
	f.orgB, projB = seedOrganization(t, db, f.owner, "mcp-org-b-"+orgBMarker)

	// Organization A: 25 workspaces, 12 tagged env; the first holds the runs, a sensitive variable
	// and a state version with a sensitive output.
	for i := range 25 {
		ws := models.Workspace{ProjectID: projA.ID, Name: fmt.Sprintf("mcp-ws-%02d", i), ExecutionMode: "remote"}
		mustCreate(t, db, &ws)
		bothTags := i%2 == 0 && i < 24
		wsID := ws.ID
		if bothTags || i == 23 {
			mustCreate(t, db, &models.TagBinding{Key: "env", Value: "prod", WorkspaceID: &wsID})
		}
		if bothTags || i == 24 {
			mustCreate(t, db, &models.TagBinding{Key: "team", Value: "web", WorkspaceID: &wsID})
		}
		f.wsA = append(f.wsA, ws)
	}
	done := time.Date(2026, 12, 19, 8, 0, 0, 0, time.UTC)
	f.runA = models.Run{
		WorkspaceID: f.wsA[0].ID, Operation: models.RunOperationPlanOnly, Status: models.RunStatusPlannedAndFinished,
		Assessment: true, CompletedAt: &done, PlanOutput: planWithChanges(600), Message: "drift check",
		StartedAt: &done, PlanCompletedAt: &done,
	}
	f.applyRun = models.Run{WorkspaceID: f.wsA[0].ID, Operation: models.RunOperationPlanAndApply, Status: models.RunStatusApplied, Message: "user run", CompletedAt: &done}
	otherProject := models.Project{ID: uuid.New(), OrganizationID: f.orgA.ID, Name: "mcp-other-project"}
	f.wsOtherProject = models.Workspace{ProjectID: otherProject.ID, Name: "mcp-other-workspace", ExecutionMode: "remote"}
	mustCreate(t, db, &otherProject, &f.wsOtherProject)
	f.runOtherProject = models.Run{
		WorkspaceID: f.wsOtherProject.ID, Operation: models.RunOperationPlanOnly, Status: models.RunStatusPlannedAndFinished,
		StartedAt: &done, PlanCompletedAt: &done, CompletedAt: &done,
	}
	sv := models.StateVersion{WorkspaceID: f.wsA[0].ID, Version: 1}
	mustCreate(t, db, &f.runA, &f.applyRun, &f.runOtherProject,
		&models.Variable{WorkspaceID: f.wsA[0].ID, Key: "db_password", Value: apiCanary, Sensitive: true}, &sv)
	mustCreate(t, db, &models.StateVersionOutput{StateVersionID: sv.ID, Name: "secret", Value: `"` + apiCanary + `"`, Sensitive: true})
	// The values a run was started with and the record of what it was handed out. Both columns hold
	// sealed text in an installation; the canary stands in for it, so an answer with either shows.
	mustCreate(t, db, &models.RunVariable{RunID: f.runA.ID, Key: "db_password", SealedValue: apiCanary},
		&models.JobSecretRecord{RunID: &f.runA.ID, Phase: "plan", Entries: apiCanary})

	// Ansible in organization A: an inventory with variables and source vars, 25 hosts with
	// variables, and a job with extra vars and 10,050 events.
	f.invA = models.AnsibleInventory{
		OrganizationID: f.orgA.ID, ProjectID: &projA.ID, Name: "mcp-fleet", Type: models.InventoryTypeStatic,
		Variables: models.InventoryVariables{"ansible_password": apiCanary}, SourceVars: apiCanary, LastSyncLog: apiCanary,
	}
	mustCreate(t, db, &f.invA)
	for i := range 25 {
		h := models.AnsibleInventoryHost{
			InventoryID: f.invA.ID, Name: fmt.Sprintf("web%02d", i), Hostname: fmt.Sprintf("10.0.0.%d", i+1), Port: new(22), Enabled: true,
			Variables: models.InventoryVariables{"ansible_become_password": apiCanary},
		}
		mustCreate(t, db, &h)
		if i == 0 {
			f.hostA = h
		}
	}
	f.jobA = models.AnsibleJob{
		ProjectID: projA.ID, InventoryID: f.invA.ID, Name: "mcp-deploy", Status: models.AnsibleJobStatus("successful"),
		ExtraVars: models.JobExtraVars{"token": apiCanary},
	}
	mustCreate(t, db, &f.jobA)
	mustCreate(t, db, &models.JobSecretRecord{AnsibleJobID: &f.jobA.ID, Phase: "run", Entries: apiCanary})
	events := make([]models.AnsibleJobEvent, 0, jobEvents)
	for c := 1; c <= jobEvents; c++ {
		out := fmt.Sprintf("event %d\n", c)
		var line string
		switch c {
		case jobEvents:
			line = fmt.Sprintf(`{"_event":"v2_runner_on_ok","task":{"name":"task"},"hosts":{"web00":{"stdout":%q,"invocation":{"module_args":{"password":%q}},"ansible_facts":{"private_fact":%q},"result":%q}}}`, finalMarker, apiCanary, apiCanary, apiCanary)
		case jobEvents - 1:
			line = fmt.Sprintf(`{"_event":"v2_runner_on_ok","task":{"name":"hidden task"},"hosts":{"web00":{"censored":%q}}}`, censorMarker)
		}
		if line != "" {
			data, err := ansible.DecodeEventLine(line)
			require.NoError(t, err)
			row, _, ok := ansible.ParseJSONLEvent(f.jobA.ID, data, line, done)
			require.True(t, ok)
			row.Counter = c
			events = append(events, *row)
			continue
		}
		event := models.AnsibleJobEvent{JobID: f.jobA.ID, Counter: c, Event: "runner_output", Stdout: out, Timestamp: done}
		switch c {
		case jobEvents - 2: // a callback's line that failed to decode
			event.Stdout = `{"_event":"v2_runner_on_ok","result":{"private":"` + apiCanary + `"`
		case jobEvents - 3:
			event.Event, event.Stdout = "workload_identity", executorNotice+"\n"
		}
		events = append(events, event)
	}
	if err := db.CreateInBatches(events, 1000).Error; err != nil {
		t.Fatalf("seed job events: %v", err)
	}

	// Organization B: one of everything, each name carrying the marker.
	f.wsB = models.Workspace{ProjectID: projB.ID, Name: "ws-" + orgBMarker, ExecutionMode: "remote"}
	mustCreate(t, db, &f.wsB)
	f.runB = models.Run{
		WorkspaceID: f.wsB.ID, Operation: models.RunOperationPlanOnly, Status: models.RunStatusPlannedAndFinished,
		Assessment: true, CompletedAt: &done, PlanOutput: planWithChanges(1), Message: orgBMarker,
	}
	f.invB = models.AnsibleInventory{OrganizationID: f.orgB.ID, ProjectID: &projB.ID, Name: "inv-" + orgBMarker, Type: models.InventoryTypeStatic}
	mustCreate(t, db, &f.runB, &f.invB)
	f.jobB = models.AnsibleJob{ProjectID: projB.ID, InventoryID: f.invB.ID, Name: "job-" + orgBMarker, Status: models.AnsibleJobStatus("successful")}
	mustCreate(t, db, &f.jobB)

	// The read-only team of organization A, with read on its project.
	f.teamA = models.Team{ID: uuid.New(), OrganizationID: f.orgA.ID, Name: "mcp-readers"}
	access := "read"
	mustCreate(t, db, &f.teamA, &models.TeamProjectAccess{TeamID: f.teamA.ID, ProjectID: projA.ID, Access: &access},
		&models.TeamOrganizationAccess{TeamID: f.teamA.ID, ReadAnsible: true})

	orgRepo := repository.NewOrganizationRepository(db)
	f.keys = apikey.NewService(repository.NewAPIKeyRepository(db), orgRepo, repository.NewProjectRepository(db), repository.NewTeamRepository(db))
	authService := auth.NewService(repository.NewUserRepository(db))
	authService.SetAPIKeyService(f.keys)
	var err error
	if _, f.ownerToken, err = f.keys.CreateUserToken(f.owner.ID, "mcp-owner", nil); err != nil {
		t.Fatalf("mint the owner token: %v", err)
	}
	objects := http.NewServeMux()
	objects.HandleFunc("HEAD /mcp-test", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	logText := logBeginning + strings.Repeat("Earlier output.\n", 20<<10) + logEnding
	for _, path := range []string{
		models.RunLogKey(f.runA.ID, "plan"), models.RunLogKey(f.applyRun.ID, "apply"),
		models.RunLogKey(f.runOtherProject.ID, "plan"),
	} {
		objects.HandleFunc("GET /mcp-test/"+path, func(w http.ResponseWriter, r *http.Request) {
			http.ServeContent(w, r, "run.log", time.Time{}, strings.NewReader(logText))
		})
	}

	store := httptest.NewServer(objects)
	t.Cleanup(store.Close)
	logStore, err := storage.NewS3Client(t.Context(), storage.S3Config{
		Endpoint: strings.TrimPrefix(store.URL, "http://"), Region: "garage",
		AccessKeyID: "fixture", SecretAccessKey: "fixture", Bucket: "mcp-test",
		ForcePathStyle: true, RequireExistingBucket: true,
	})
	require.NoError(t, err)
	t.Setenv("CACHE_JANITOR", "off")
	t.Setenv("STACKWEAVER_PROTECTED_PLAN_DELIVERY", "false")
	gin.SetMode(gin.TestMode)
	router, _ := apiroutes.SetupRoutes(db, nil, nil, queue.Prepared{}, authService, nil, nil, nil, f.keys, nil, nil,
		nil, v2routes.WithStorage(logStore))
	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.requestsMu.Lock()
		f.requests = append(f.requests, r.URL.Path)
		f.requestsMu.Unlock()
		router.ServeHTTP(w, r)
	}))
	t.Cleanup(f.server.Close)
	return f
}

// teamToken mints a token for team A the way the team token endpoint does.
func (f *apiFixture) teamToken(expires *time.Time) string {
	f.t.Helper()
	_, token, err := f.keys.CreateTeamToken(f.owner.ID, f.teamA.ID, f.orgA.ID, expires)
	if err != nil {
		f.t.Fatalf("mint a team token: %v", err)
	}
	return token
}

// session connects an MCP host to a server that reads with the given token.
func (f *apiFixture) session(token string, strict bool) *mcp.ClientSession {
	f.t.Helper()
	client, err := apiclient.New(apiclient.Config{Origin: f.server.URL, Token: token, CacheDir: f.t.TempDir()})
	require.NoError(f.t, err)
	_, err = client.Load(f.t.Context())
	require.NoError(f.t, err)
	return connectHost(f.t, NewCatalogueServer(client, Config{Token: token, Organization: f.orgA.Name, StrictOrganization: strict}, "test"))
}

func (f *apiFixture) requestPaths() []string {
	f.requestsMu.Lock()
	defer f.requestsMu.Unlock()
	return append([]string(nil), f.requests...)
}

func (f *apiFixture) calls(other bool) map[string]map[string]any {
	org, ws, run, inventory, job := f.orgA, f.wsA[0], f.runA, f.invA, f.jobA
	applyID := f.applyRun.ID
	if other {
		applyID = f.runB.ID
		org, ws, run, inventory, job = f.orgB, f.wsB, f.runB, f.invB, f.jobB
	}
	return map[string]map[string]any{
		"get-api-v2-account-details":                              nil,
		organizationList:                                          nil,
		"get-api-v2-organizations-name-workspaces":                {"name": org.Name, "include": "current_assessment_result"},
		"get-api-v2-organizations-name-workspaces-workspace_name": {"name": org.Name, "workspace_name": ws.Name, "include": "current_assessment_result"},
		"get-api-v2-workspaces-id":                                {"id": ws.ID, "include": "current_assessment_result"},
		"get-api-v2-workspaces-id-runs":                           {"id": ws.ID},
		"get-api-v2-runs-id":                                      {"id": run.ID},
		"get-api-v2-plans-id-changes":                             {"id": run.ID},
		"get-api-v2-assessment-results-id":                        {"id": run.ID},
		"get-api-v2-runs-id-logs-plan":                            {"id": run.ID, "tail_bytes": 16},
		"get-api-v2-runs-id-logs-apply":                           {"id": applyID, "tail_bytes": 16},
		"get-api-v2-organizations-name-ansible-inventories":       {"name": org.Name},
		"get-api-v2-ansible-inventories-id-hosts":                 {"id": inventory.ID.String()},
		"get-api-v2-organizations-name-ansible-jobs":              {"name": org.Name},
		"get-api-v2-ansible-jobs-id":                              {"id": job.ID.String()},
		"get-api-v2-ansible-jobs-id-events":                       {"id": job.ID.String(), "last_page": true},
	}
}

func result(t *testing.T, cs *mcp.ClientSession, key string, args map[string]any) (string, bool) {
	t.Helper()
	res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: key, Arguments: args})
	require.NoError(t, err, key)
	if res.IsError {
		require.Len(t, res.Content, 1)
		return res.Content[0].(*mcp.TextContent).Text, false
	}
	require.Len(t, res.Content, 2)
	require.Equal(t, dataNotice, res.Content[0].(*mcp.TextContent).Text)
	return res.Content[1].(*mcp.TextContent).Text, true
}

// requireStoredCanaries fails unless every store AC-05 names holds the canary, so its absence from
// the answers is the server's doing. The API shows the first group to its owner; the rest it masks or
// never serves.
func (f *apiFixture) requireStoredCanaries(t *testing.T) {
	for path, want := range map[string][]string{
		"/plans/" + f.runA.ID + "/json-output":                                           {`"after":{"input":"` + apiCanary + `"}`},
		"/ansible/hosts/" + f.hostA.ID.String():                                          {`"ansible_become_password":"` + apiCanary + `"`},
		"/ansible/inventories/" + f.invA.ID.String():                                     {`"ansible_password":"` + apiCanary + `"`, `"source-vars":"` + apiCanary + `"`},
		"/ansible/jobs/" + f.jobA.ID.String() + "/events?page[size]=5&page[number]=2010": {apiCanary},
	} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, f.server.URL+"/api/v2"+path, nil)
		require.NoError(t, err)
		req.Header.Set("Authorization", "Bearer "+f.ownerToken)
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
		require.Equal(t, http.StatusOK, resp.StatusCode, path)
		for _, text := range want {
			require.Contains(t, string(body), text, path)
		}
	}
	for _, row := range []struct {
		table, column, where string
		id                   any
	}{
		{"variables", "value", "workspace_id", f.wsA[0].ID},
		{"state_version_outputs", "value", "name", "secret"},
		{"ansible_jobs", "extra_vars", "id", f.jobA.ID},
		{"run_variables", "value", "run_id", f.runA.ID},
		{"job_secret_records", "entries", "run_id", f.runA.ID},
		{"job_secret_records", "entries", "ansible_job_id", f.jobA.ID},
	} {
		var stored string
		require.NoError(t, f.db.Table(row.table).Select(row.column+"::text").Where(row.where+" = ?", row.id).Scan(&stored).Error)
		require.Contains(t, stored, apiCanary, row.table)
	}
}

func TestMCPServerAgainstTheAPI(t *testing.T) {
	f := setupAPIFixture(t)
	token := f.teamToken(nil)
	host := f.session(token, false)
	inputs := f.calls(false)
	other := f.calls(true)
	list, err := host.ListTools(t.Context(), nil)
	require.NoError(t, err)
	require.Len(t, list.Tools, len(inputs))

	t.Run("the canary is where each store keeps it", f.requireStoredCanaries)

	for _, tool := range list.Tools {
		t.Run(tool.Name, func(t *testing.T) {
			args, ok := inputs[tool.Name]
			require.True(t, ok)
			answer, ok := result(t, host, tool.Name, args)
			require.True(t, ok, answer)
			require.NotContains(t, answer, apiCanary)
			require.NotContains(t, answer, token)
			require.NotContains(t, answer, orgBMarker)
			switch tool.Name {
			case "get-api-v2-runs-id-logs-plan", "get-api-v2-runs-id-logs-apply":
				var tail struct {
					Text      string
					Truncated bool
					Start     int64
				}
				require.NoError(t, json.Unmarshal([]byte(answer), &tail))
				require.Equal(t, logEnding, tail.Text)
				require.True(t, tail.Truncated)
				require.Greater(t, tail.Start, int64(256<<10))
				first, ok := result(t, host, tool.Name, map[string]any{
					"id": args["id"], "before": len(logBeginning),
				})
				require.True(t, ok, first)
				require.JSONEq(t, `{"text":"Beginning of the run.\n","truncated":true,"start":0}`, first)
			case "get-api-v2-ansible-jobs-id-events":
				require.Contains(t, answer, `"task-output":"`+finalMarker+`"`)
				require.Contains(t, answer, `"task-output":"`+censorMarker+`"`)
				require.Contains(t, answer, `"task-output":"`+executorNotice+`"`)
				require.Contains(t, answer, "output not shown: this line is not a structured event")
				require.Contains(t, answer, `"counter":10050`)
				require.NotContains(t, answer, "event-data")
			case "get-api-v2-organizations-name-workspaces", "get-api-v2-workspaces-id", "get-api-v2-organizations-name-workspaces-workspace_name":
				require.Contains(t, answer, `"included":[{`)
				require.Contains(t, answer, `"drifted":true`)
			}
			answer, ok = result(t, host, tool.Name, other[tool.Name])
			if ok && tool.Name != organizationList && tool.Name != "get-api-v2-account-details" {
				require.Contains(t, answer, `"data":[]`, tool.Name)
			}
			if !ok {
				require.Contains(t, []string{notFound, notPermitted}, answer, tool.Name)
			}
			for _, hidden := range []string{orgBMarker, f.orgB.ID.String(), f.wsB.ID, f.runB.ID, f.invB.ID.String(), f.jobB.ID.String()} {
				require.NotContains(t, answer, hidden)
			}
		})
	}

	t.Run("invalid paginated arguments", func(t *testing.T) {
		start := len(f.requestPaths())
		answer, ok := result(t, host, "get-api-v2-runs-id-logs-apply", map[string]any{"id": f.runA.ID})
		require.False(t, ok)
		require.Equal(t, invalidArguments, answer)
		answer, ok = result(t, host, "get-api-v2-ansible-jobs-id-events", map[string]any{
			"id": f.jobA.ID.String(), "last_page": true, "filter_status": "not-a-status",
		})
		require.False(t, ok)
		require.Equal(t, invalidArguments, answer)
		require.Equal(t, []string{
			"/api/v2/runs/" + f.runA.ID + "/logs/apply", "/api/v2/ansible/jobs/" + f.jobA.ID.String() + "/events",
		}, f.requestPaths()[start:])
	})

	t.Run("page sequences", func(t *testing.T) {
		var wantWorkspaceIDs []string
		for i := 0; i < 24; i += 2 {
			wantWorkspaceIDs = append(wantWorkspaceIDs, f.wsA[i].ID)
		}
		var workspaceIDs []string
		for _, tc := range []struct {
			key         string
			args        map[string]any
			size, pages int
		}{
			{key: "get-api-v2-organizations-name-workspaces", args: map[string]any{
				"filter_tagged": []map[string]string{{"key": "env", "value": "prod"}, {"key": "team", "value": "web"}},
				"include":       "current_assessment_result",
			}, size: 5, pages: 3},
			{key: "get-api-v2-plans-id-changes", args: map[string]any{"id": f.runA.ID}, size: 100, pages: 6},
			{key: "get-api-v2-ansible-jobs-id-events", args: map[string]any{"id": f.jobA.ID.String()}, size: 500, pages: 21},
		} {
			tc.args["page_size"] = tc.size
			for i := 1; i <= tc.pages; i++ {
				tc.args["page_number"] = i
				answer, ok := result(t, host, tc.key, tc.args)
				require.True(t, ok, answer)
				require.NotContains(t, answer, apiCanary)
				var doc struct {
					Data json.RawMessage `json:"data"`
					Meta struct {
						Pagination struct {
							Page int  `json:"current-page"`
							Next *int `json:"next-page"`
						} `json:"pagination"`
					} `json:"meta"`
				}
				require.NoError(t, json.Unmarshal([]byte(answer), &doc))
				if tc.key == "get-api-v2-organizations-name-workspaces" {
					var rows []struct {
						ID string `json:"id"`
					}
					require.NoError(t, json.Unmarshal(doc.Data, &rows))
					for _, row := range rows {
						workspaceIDs = append(workspaceIDs, row.ID)
					}
				}
				require.Equal(t, i, doc.Meta.Pagination.Page)
				if i < tc.pages {
					require.NotNil(t, doc.Meta.Pagination.Next)
					require.Equal(t, i+1, *doc.Meta.Pagination.Next)
				} else {
					require.Nil(t, doc.Meta.Pagination.Next)
				}
			}
		}
		slices.Sort(wantWorkspaceIDs)
		require.Equal(t, wantWorkspaceIDs, slices.Sorted(slices.Values(workspaceIDs)))
	})

	t.Run("team limited to one project", func(t *testing.T) {
		const listWorkspaces = "get-api-v2-organizations-name-workspaces"
		const planLog = "get-api-v2-runs-id-logs-plan"
		listArgs := map[string]any{"name": f.orgA.Name, "page_size": 100}
		logArgs := map[string]any{"id": f.runOtherProject.ID, "tail_bytes": len(logEnding)}
		owner := f.session(f.ownerToken, false)
		answer, ok := result(t, owner, listWorkspaces, listArgs)
		require.True(t, ok, answer)
		require.Contains(t, answer, f.wsOtherProject.ID)
		answer, ok = result(t, owner, planLog, logArgs)
		require.True(t, ok, answer)
		require.Contains(t, answer, strings.TrimSpace(logEnding))

		answer, ok = result(t, host, listWorkspaces, listArgs)
		require.True(t, ok, answer)
		require.Contains(t, answer, f.wsA[0].ID)
		require.NotContains(t, answer, f.wsOtherProject.ID)
		answer, ok = result(t, host, planLog, logArgs)
		require.False(t, ok, answer)
		require.Contains(t, []string{notFound, notPermitted}, answer)
	})

	t.Run("strict org checks the current token on every applicable call", func(t *testing.T) {
		user := f.session(f.ownerToken, true)
		start := len(f.requestPaths())
		answer, ok := result(t, user, "get-api-v2-runs-id", inputs["get-api-v2-runs-id"])
		require.False(t, ok)
		require.Contains(t, answer, "could not confirm")
		require.Equal(t, []string{"/api/v2/organizations"}, f.requestPaths()[start:])

		start = len(f.requestPaths())
		answer, ok = result(t, user, "get-api-v2-organizations-name-workspaces", other["get-api-v2-organizations-name-workspaces"])
		require.False(t, ok)
		require.Contains(t, answer, "names a different one")
		require.Len(t, f.requestPaths(), start)

		_, orgToken, err := f.keys.CreateOrganizationToken(f.owner.ID, f.orgA.ID, nil)
		require.NoError(t, err)
		for _, credential := range []string{token, orgToken} {
			strict, normal := f.session(credential, true), f.session(credential, false)
			for key, args := range inputs {
				want, ok := result(t, normal, key, args)
				require.True(t, ok, "%s: %s", key, want)
				got, ok := result(t, strict, key, args)
				require.True(t, ok, "%s: %s", key, got)
				require.JSONEq(t, want, got, key)
			}
		}

		strict := f.session(token, true)
		revoke, err := http.NewRequestWithContext(t.Context(), http.MethodDelete, f.server.URL+"/api/v2/teams/"+f.teamA.ID.String()+"/authentication-token", http.NoBody)
		require.NoError(t, err)
		revoke.Header.Set("Authorization", "Bearer "+f.ownerToken)
		revoked, err := http.DefaultClient.Do(revoke)
		require.NoError(t, err)
		require.NoError(t, revoked.Body.Close())
		require.Equal(t, http.StatusNoContent, revoked.StatusCode)
		start = len(f.requestPaths())
		answer, ok = result(t, strict, "get-api-v2-runs-id", inputs["get-api-v2-runs-id"])
		require.False(t, ok)
		require.Equal(t, tokenRejected, answer)
		require.Equal(t, []string{"/api/v2/organizations"}, f.requestPaths()[start:])
		for _, key := range []string{"get-api-v2-runs-id-logs-plan", "get-api-v2-ansible-jobs-id-events"} {
			answer, ok = result(t, host, key, inputs[key])
			require.False(t, ok)
			require.Equal(t, tokenRejected, answer)
		}
	})
}

func TestMCPServerExpiry(t *testing.T) {
	f := setupAPIFixture(t)
	expires := time.Now().Add(time.Hour)
	token := f.teamToken(&expires)
	host := f.session(token, false)
	key := "get-api-v2-runs-id-logs-plan"
	args := f.calls(false)[key]
	answer, ok := result(t, host, key, args)
	require.True(t, ok, answer)
	require.NoError(t, f.db.Model(&models.APIKey{}).Where("team_id = ?", f.teamA.ID).Update("expires_at", time.Now().Add(-time.Hour)).Error)
	answer, ok = result(t, host, key, args)
	require.False(t, ok)
	require.Equal(t, tokenRejected, answer)
}
