package commands

import (
	"context"
	"fmt"
	"runtime/debug"
	"strings"
	"sync"

	"github.com/nanostack-dev/echopoint-runner/pkg/node"
)

const saltimbanqueModule = "github.com/nanostack-dev/saltimbanque"

// minBrowsers lets two browser steps of one flow run side by side.
const minBrowsers = 2

// localBrowser starts Chromium once for all flows of a run, and only when a flow
// has a browser step.
type localBrowser struct {
	parallel int

	once sync.Once
	host *node.BrowserHost
	err  error
}

// start returns the host that runs browser steps. Its error is one sentence for
// the person at this machine, with the command that repairs it.
func (b *localBrowser) start(ctx context.Context) (*node.BrowserHost, error) {
	b.once.Do(func() {
		b.host, b.err = node.NewBrowserHost(ctx, node.BrowserOptions{
			MaxConcurrent: max(minBrowsers, b.parallel),
			// Request steps reach localhost and private addresses from here too.
			Network: node.BrowserNetworkPrivate,
		})
		if b.err != nil && ctx.Err() == nil {
			b.err = fmt.Errorf("no browser starts on this machine (%s). Install one with: %s",
				strings.TrimPrefix(b.err.Error(), "start the browser: "), installBrowserCommand())
		}
	})
	return b.host, b.err
}

// installBrowserCommand installs the build that the embedded saltimbanque is
// tested with.
func installBrowserCommand() string {
	version := "latest"
	if build, ok := debug.ReadBuildInfo(); ok {
		for _, dependency := range build.Deps {
			if dependency.Path == saltimbanqueModule {
				version = dependency.Version
			}
		}
	}
	return "go run " + saltimbanqueModule + "/cmd/saltimbanque@" + version + " install"
}
