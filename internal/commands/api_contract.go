package commands

import (
	"sync"

	"github.com/getkin/kin-openapi/openapi3"

	"echopoint-cli/internal/api"
)

// apiContract parses the embedded API contract once per process. The tests run
// many commands in one process, and each parse of the whole contract costs more
// than the rest of the command. Callers must not change the document.
//
//nolint:gochecknoglobals // one lazily parsed copy of an embedded constant
var apiContract = sync.OnceValues(func() (*openapi3.T, error) {
	return openapi3.NewLoader().LoadFromData(api.OpenAPISpec)
})
