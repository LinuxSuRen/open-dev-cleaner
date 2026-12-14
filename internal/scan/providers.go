package scan

import (
	"bytes"
	"context"
	"os/exec"
	"time"
)

// RunCmd executes an external CLI honoring Env.NoExternal with a timeout.
// It returns stdout; it is exported for sibling packages (migrate) that
// probe tool settings.
func RunCmd(ctx context.Context, env *Env, timeout time.Duration, name string, args ...string) (string, error) {
	return runCmd(ctx, env, timeout, name, args...)
}

// runCmd executes an external CLI honoring Env.NoExternal with a timeout.
// Returns trimmed stdout. A missing binary returns an error.
func runCmd(ctx context.Context, env *Env, timeout time.Duration, name string, args ...string) (string, error) {
	if env == nil || env.NoExternal {
		return "", errNoExternal
	}
	c, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(c, name, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	cmd.Stdin = nil
	if err := cmd.Run(); err != nil {
		return stdout.String(), err
	}
	return stdout.String(), nil
}

type constErr string

func (e constErr) Error() string { return string(e) }

const errNoExternal = constErr("external commands disabled")

// DefaultProviders returns every built-in provider in display order.
func DefaultProviders() []Provider {
	return []Provider{
		&DockerProvider{},
		&KubeProvider{},
		&GoProvider{},
		&NodeProvider{},
		&JavaProvider{},
		&PythonProvider{},
		&RustProvider{},
		&DotNetProvider{},
		&WorkspaceProvider{},
		&MobileProvider{},
		&OllamaProvider{},
		&AIProvider{},
		&VersionsProvider{},
		&EditorProvider{},
		&AppCacheProvider{},
		&BrowserProvider{},
		&OSProvider{},
	}
}
