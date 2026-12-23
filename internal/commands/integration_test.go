package commands

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"echopoint-cli/internal/api"
)

// integrationBody is the GET /integrations/{id} answer connect reads; a
// protocol marks a database package.
func integrationBody(id, protocol string) map[string]any {
	body := map[string]any{
		"id": id, "name": id, "api_version": "v1", "licensed": true, "operation_count": 0, "event_count": 0,
		"branding": map[string]any{}, "docs_url": "", "guide": "", "base_url": "", "curated": []any{},
		"presets": []any{}, "connection": map[string]any{
			"registration": "none", "signed": false,
			"fields": []any{map[string]any{"name": "url", "label": "URL", "secret": true, "optional": false}},
		},
	}
	if protocol != "" {
		body["protocol"] = protocol
	}
	return body
}

func TestIntegrationConnectSendsTheKeyFromStandardInput(t *testing.T) {
	stub := newAPIStub(
		t,
	).on(http.MethodGet, "/integrations/stripe", http.StatusOK, integrationBody("stripe", "")).on(http.MethodPut, "/integrations/stripe/connections/dev", http.StatusOK, api.IntegrationConnection{
		Id: uuid.New(), Integration: "stripe", EnvironmentKey: "dev", KeyHint: "rk_test_…a1B2", Signed: true,
		Checks: []api.IntegrationCheck{}, CheckedAt: time.Now(), CreatedAt: time.Now(),
	})
	state := makeState(t, "", "session-token", stub.server.URL)
	cmd := newIntegrationConnectCmd(state)
	cmd.SetArgs([]string{"stripe", "--env", "dev"})
	cmd.SetIn(strings.NewReader("rk_test_secret_from_stdin\n"))
	cmd.SetOut(io.Discard)

	if err := cmd.Execute(); err != nil {
		t.Fatalf("connect: %v", err)
	}
	sent := stub.requestsTo(http.MethodPut, "/integrations/stripe/connections/dev")
	if len(sent) != 1 {
		t.Fatalf("connect requests = %d, want 1", len(sent))
	}
	var body api.IntegrationConnectRequest
	if err := json.Unmarshal(sent[0].body, &body); err != nil || body.SecretKey == nil {
		t.Fatalf("body = %s, want a secret_key", sent[0].body)
	}
	if *body.SecretKey != "rk_test_secret_from_stdin" {
		t.Errorf("secret_key = %q, want the key read from stdin", *body.SecretKey)
	}
}

func TestIntegrationConnectSendsADatabaseURLAndTheWritesChoice(t *testing.T) {
	for _, allow := range []bool{true, false} {
		stub := newAPIStub(t).
			on(http.MethodGet, "/integrations/postgres", http.StatusOK, integrationBody("postgres", "postgres")).
			on(http.MethodPut, "/integrations/postgres/connections/dev", http.StatusOK, api.IntegrationConnection{
				Id: uuid.New(), Integration: "postgres", EnvironmentKey: "dev", KeyHint: "postgres://u:•••@db/app",
				WritesAllowed: allow, Checks: []api.IntegrationCheck{}, CheckedAt: time.Now(), CreatedAt: time.Now(),
			})
		state := makeState(t, "", "session-token", stub.server.URL)
		cmd := newIntegrationConnectCmd(state)
		args := []string{"postgres", "--env", "dev"}
		if allow {
			args = append(args, "--allow-writes")
		}
		cmd.SetArgs(args)
		cmd.SetIn(strings.NewReader("postgres://u:secret@db/app\n"))
		cmd.SetOut(io.Discard)

		if err := cmd.Execute(); err != nil {
			t.Fatalf("connect (allow-writes %v): %v", allow, err)
		}
		var body api.IntegrationConnectRequest
		if err := json.Unmarshal(
			stub.requestsTo(http.MethodPut, "/integrations/postgres/connections/dev")[0].body, &body,
		); err != nil {
			t.Fatal(err)
		}
		if body.SecretKey != nil {
			t.Errorf("secret_key = %q, want the URL in credentials only", *body.SecretKey)
		}
		if body.Credentials == nil || (*body.Credentials)["url"] != "postgres://u:secret@db/app" {
			t.Errorf("credentials = %v, want url from stdin", body.Credentials)
		}
		if body.WritesAllowed == nil || *body.WritesAllowed != allow {
			t.Errorf("writes_allowed = %v, want %v sent explicitly", body.WritesAllowed, allow)
		}
	}
}

func TestIntegrationConnectRefusesAllowWritesForAVendorAPI(t *testing.T) {
	stub := newAPIStub(t).on(http.MethodGet, "/integrations/stripe", http.StatusOK, integrationBody("stripe", ""))
	state := makeState(t, "", "session-token", stub.server.URL)
	cmd := newIntegrationConnectCmd(state)
	cmd.SetArgs([]string{"stripe", "--env", "dev", "--allow-writes"})
	cmd.SetIn(strings.NewReader("rk_test_key\n"))
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)

	err := cmd.Execute()
	if err == nil || !strings.Contains(err.Error(), "only to a database") {
		t.Fatalf("err = %v, want --allow-writes refused for a vendor API", err)
	}
	if len(stub.requestsTo(http.MethodPut, "/integrations/stripe/connections/dev")) != 0 {
		t.Error("a connect request was sent")
	}
}

func TestIntegrationConnectRefusesAnEmptyKeyBeforeAnyRequest(t *testing.T) {
	stub := newAPIStub(t)
	state := makeState(t, "", "session-token", stub.server.URL)
	cmd := newIntegrationConnectCmd(state)
	cmd.SetArgs([]string{"stripe", "--env", "dev"})
	cmd.SetIn(strings.NewReader(""))
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)

	err := cmd.Execute()
	if err == nil || !strings.Contains(err.Error(), "standard input") {
		t.Fatalf("err = %v, want it to ask for the key on standard input", err)
	}
	if len(stub.requestsTo(http.MethodPut, "/integrations/stripe/connections/dev")) != 0 {
		t.Error("a request was sent without a key")
	}
}

func TestIntegrationRefuseSendsEachKindAndKey(t *testing.T) {
	stub := newAPIStub(t).on(http.MethodPut, "/integrations/stripe/choices", http.StatusNoContent, nil)
	state := makeState(t, "", "session-token", stub.server.URL)
	cmd := newIntegrationChoiceCmd(state, "refuse", api.Refused)
	cmd.SetArgs([]string{"stripe", "operation:quote.list", "event:quote.created"})
	cmd.SetOut(io.Discard)

	if err := cmd.Execute(); err != nil {
		t.Fatalf("refuse: %v", err)
	}
	var body api.IntegrationChoicesRequest
	if err := json.Unmarshal(
		stub.requestsTo(http.MethodPut, "/integrations/stripe/choices")[0].body,
		&body,
	); err != nil {
		t.Fatal(err)
	}
	want := []api.IntegrationChoiceInput{
		{Kind: api.IntegrationItemKindOperation, Key: "quote.list", Choice: api.Refused},
		{Kind: api.IntegrationItemKindEvent, Key: "quote.created", Choice: api.Refused},
	}
	if len(body.Items) != 2 || body.Items[0] != want[0] || body.Items[1] != want[1] {
		t.Errorf("items = %+v, want %+v", body.Items, want)
	}
}

func TestIntegrationItemsRefusesAnUnknownKind(t *testing.T) {
	if _, err := itemFilter("webhook", nil, ""); err == nil {
		t.Fatal("want an error for --kind webhook")
	}
	filter, err := itemFilter("event", []string{"billing"}, "refused")
	if err != nil || *filter.Kind != api.IntegrationItemKindEvent || *filter.Choice != api.Refused ||
		filter.Areas[0] != "billing" {
		t.Fatalf("filter = %+v, err = %v", filter, err)
	}
}
