package commands

import (
	"net/http"
	"strings"
	"testing"
)

func TestCollectionUpdateSendsExactlyTheFlagsPassed(t *testing.T) {
	id := idFor("1").String()
	stub := newAPIStub(
		t,
	).on(http.MethodPut, "/collections/"+id, http.StatusOK, map[string]any{"id": id, "name": "Payments"})

	_, _, err := execute(t, newCollectionCmd(stub.tableState(t)), "", "update", id, "--description", "")
	if err != nil {
		t.Fatal(err)
	}

	sent := bodyOf(t, stub.requestsTo(http.MethodPut, "/collections/"+id)[0])
	if description, has := sent["description"]; !has || description != "" || len(sent) != 1 {
		t.Errorf("sent %v, want an empty description only", sent)
	}
}

func TestCollectionUpdateRefusesNothingToChange(t *testing.T) {
	id := idFor("1").String()
	for name, tc := range map[string]struct {
		args []string
		want string
	}{
		"no flag":    {[]string{"update", id}, "pass at least one of --name and --description"},
		"empty name": {[]string{"update", id, "--name", " "}, "--name must not be empty"},
	} {
		t.Run(name, func(t *testing.T) {
			stub := newAPIStub(t)

			_, _, err := execute(t, newCollectionCmd(stub.tableState(t)), "", tc.args...)

			if err == nil || !strings.Contains(err.Error(), tc.want) || stub.requestCount() != 0 {
				t.Errorf("err = %v, %d requests", err, stub.requestCount())
			}
		})
	}
}
