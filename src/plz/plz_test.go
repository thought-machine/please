package plz

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/thought-machine/please/src/cli"
	"github.com/thought-machine/please/src/core"
)

func TestStripHost(t *testing.T) {
	hostArch := cli.HostArch()
	testData := []struct {
		Name     string
		Plugin   string
		Label    string
		Expected string
	}{
		{
			Name:     "Leaves no subrepo",
			Label:    "//foo:bar",
			Expected: "//foo:bar",
		},
		{
			Name:     "Strips host arch",
			Label:    fmt.Sprintf("@%v//foo:bar", hostArch.String()),
			Expected: "//foo:bar",
		},
		{
			Name:     "Leaves target arch",
			Label:    fmt.Sprintf("@%v//foo:bar", "foo_bar64"),
			Expected: "@foo_bar64//foo:bar",
		},
		{
			Name:     "Strips plugin repo",
			Label:    "@go//foo:bar",
			Plugin:   "go",
			Expected: "//foo:bar",
		},
		{
			Name:     "Leaves different subrepo",
			Label:    "@python//foo:bar",
			Plugin:   "go",
			Expected: "@python//foo:bar",
		},
		{
			Name:     "Strips host plugin repo",
			Label:    fmt.Sprintf("@%v//foo:bar", core.SubrepoArchName("go", cli.HostArch())),
			Plugin:   "go",
			Expected: "//foo:bar",
		},
		{
			Name:     "Strips host but leaves different subrepo",
			Label:    fmt.Sprintf("@%v//foo:bar", core.SubrepoArchName("python", cli.HostArch())),
			Plugin:   "go",
			Expected: "@python//foo:bar",
		},
	}

	for _, test := range testData {
		t.Run(test.Name, func(t *testing.T) {
			config := core.DefaultConfiguration()
			config.PluginDefinition.Name = test.Plugin
			actual := stripHostRepoName(config, core.ParseBuildLabel(test.Label, ""))
			assert.Equal(t, core.ParseBuildLabel(test.Expected, ""), actual)
		})
	}
}

func TestFindAllBuildFilesDirectoryPatterns(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, dir := range []string{
		".", "vendor/project.git", "scratch.git", "keep.git", "keep.git/src", "projects/keep.jj", "other/drop.jj",
		"src/app", "src/node_modules/lib", "generated/tools", "generated-more", "src/.hidden", "plz-out/generated",
	} {
		require.NoError(t, os.MkdirAll(dir, 0755))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "BUILD"), nil, 0644))
	}

	config := core.DefaultConfiguration()
	config.Parse.BuildFileName = []string{"BUILD"}
	config.Parse.BlacklistDirs = []string{"node_modules", "generated", "**/*.git", "**/*.jj"}
	find := func(root string) []string {
		var files []string
		for file := range FindAllBuildFiles(config, root, "") {
			files = append(files, file)
		}
		return files
	}
	assert.ElementsMatch(t, []string{"BUILD", "src/app/BUILD"}, find("."))
	assert.Empty(t, find("vendor"))

	require.NoError(t, config.ApplyOverrides(map[string]string{
		"parse.whitelistdirs": "keep.git,projects/*.jj,generated,src/.hidden,plz-out",
	}))
	assert.ElementsMatch(t, []string{
		"BUILD", "src/app/BUILD", "keep.git/src/BUILD", "keep.git/BUILD", "projects/keep.jj/BUILD",
		"generated/tools/BUILD",
	}, find("."))
}
