package flowfile

import (
	"fmt"

	"github.com/nanostack-dev/echopoint-runner/pkg/flowdsl/sqltemplate"
)

const (
	postgresKind = "postgres"
	redisKind    = "redis"
)

// prepareDatabaseNodes makes every postgres and redis node, poll and loop
// bodies included, look the way launch hands it to the runner, so the runner's
// parse checks the rest of the node: a placeholder url (launch fills the real
// one from the database connection) and, for an inline postgres statement, the
// $1..$n placeholders and params Echopoint binds at launch.
func prepareDatabaseNodes(value any) error {
	switch typed := value.(type) {
	case map[string]any:
		if err := prepareDatabaseNode(typed); err != nil {
			return err
		}
		for _, child := range typed {
			if err := prepareDatabaseNodes(child); err != nil {
				return err
			}
		}
	case []any:
		for _, child := range typed {
			if err := prepareDatabaseNodes(child); err != nil {
				return err
			}
		}
	}
	return nil
}

func prepareDatabaseNode(node map[string]any) error {
	kind := node[keyType]
	if kind != postgresKind && kind != redisKind {
		return nil
	}
	data, ok := node["data"].(map[string]any)
	if !ok {
		return nil
	}
	if url, _ := data["url"].(string); url == "" {
		data["url"] = "{{INTEGRATION_DATABASE_URL}}"
	}
	if kind != postgresKind {
		return nil
	}
	statement, _ := data["statement"].(string)
	if !sqltemplate.HasTemplates(statement) {
		return nil
	}
	params, _ := data["params"].([]any)
	lowered, args, err := sqltemplate.Lower(statement, params)
	if err != nil {
		return fmt.Errorf("postgres node %v: statement: %w", node["id"], err)
	}
	data["statement"] = lowered
	data["params"] = args
	return nil
}
