package generate

import (
	"os"
	"os/exec"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/thought-machine/please/src/core"
)

const doNotEdit = "\n# Entries below this point are managed by Please (DO NOT EDIT)\n"

func TestUpdateGitignoreOnlyAddsFilesUnderPackage(t *testing.T) {
	for gitignore, expected := range map[string]string{
		".gitignore":         "src/foo/foo.go\nsrc/foo/sub/sub.go\nsrc/foobar/foobar.go\n",
		"src/foo/.gitignore": "foo.go\nsub/sub.go\n",
	} {
		t.Run(gitignore, func(t *testing.T) {
			setUpRepo(t)
			graph := core.NewGraph()
			labels := []core.BuildLabel{
				addGeneratedTarget(graph, "//src/foo:gen", "foo.go"),
				addGeneratedTarget(graph, "//src/foo/sub:gen", "sub.go"),
				addGeneratedTarget(graph, "//src/foobar:gen", "foobar.go"),
			}

			assert.NoError(t, UpdateGitignore(graph, labels, gitignore))

			assert.Equal(t, doNotEdit+expected, readFile(t, gitignore))
		})
	}
}

func TestLinkGeneratedSourcesChecksIgnoresInPackage(t *testing.T) {
	setUpRepo(t)
	// This matches gen.go in the repo root only, not src/foo/gen.go.
	require.NoError(t, os.WriteFile(".gitignore", []byte("/gen.go\n"), 0644))
	state := core.NewDefaultBuildState()
	state.Config.Build.UpdateGitignore = true
	label := addGeneratedTarget(state.Graph, "//src/foo:gen", "gen.go")

	LinkGeneratedSources(state, []core.BuildLabel{label})

	assert.Equal(t, doNotEdit+"gen.go\n", readFile(t, "src/foo/.gitignore"))
}

// setUpRepo makes an empty git repo and moves the test into it.
func setUpRepo(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not found")
	}
	dir := t.TempDir()
	t.Chdir(dir)
	oldRoot := core.RepoRoot
	core.RepoRoot = dir
	t.Cleanup(func() { core.RepoRoot = oldRoot })
	out, err := exec.Command("git", "init", "-q").CombinedOutput()
	require.NoError(t, err, string(out))
}

// addGeneratedTarget adds a codegen target with a single output, and makes its package directory.
func addGeneratedTarget(graph *core.BuildGraph, label, out string) core.BuildLabel {
	target := core.NewBuildTarget(core.ParseBuildLabel(label, ""))
	target.AddLabel("codegen")
	target.AddOutput(out)
	graph.AddTarget(target)
	if err := os.MkdirAll(target.Label.PackageName, 0755); err != nil {
		panic(err)
	}
	return target.Label
}

func readFile(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(name)
	require.NoError(t, err)
	return string(b)
}
