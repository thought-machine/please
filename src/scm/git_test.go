package scm

import (
	"os"
	"os/exec"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestParseChangedLines(t *testing.T) {
	b, err := os.ReadFile("src/scm/test_data/git.diff")
	assert.NoError(t, err)
	g := git{}
	m, err := g.parseChangedLines(b)
	assert.NoError(t, err)
	assert.Equal(t, map[string][]int{
		"test/python_rules/behave/BUILD":                                      {8},
		"test/python_rules/behave/features/behave_test3.feature":              {1, 10},
		"test/python_rules/behave/features/steps/behave_test_steps.py":        {24, 25, 26, 27, 28},
		"test/python_rules/behave/features/test_suite_1/behave_test1.feature": {1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12},
		"test/python_rules/behave/features/test_suite_2/behave_test2.feature": {1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12},
		"tools/please_pex/behave.py":                                          {2, 3, 10, 11, 12, 13, 14, 15, 16, 17, 24, 25, 26, 27, 28, 29, 30, 31, 32},
	}, m)
}

func TestChangedLinesIgnoresGitConfig(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not found")
	}
	dir := t.TempDir()
	t.Chdir(dir)
	run := func(args ...string) {
		t.Helper()
		args = append([]string{"-c", "user.name=test", "-c", "user.email=test@please.build", "-c", "commit.gpgsign=false"}, args...)
		out, err := exec.Command("git", args...).CombinedOutput()
		assert.NoError(t, err, string(out))
	}

	run("init", "-q")
	assert.NoError(t, os.Mkdir("b", 0755))
	for _, name := range []string{"plain.txt", "b/file.txt"} {
		assert.NoError(t, os.WriteFile(name, []byte("1\n2\n3\n4\n5\n"), 0644))
	}
	run("add", ".")
	run("commit", "-q", "-m", "first")
	run("update-ref", "refs/remotes/origin/master", "HEAD")
	for _, name := range []string{"plain.txt", "b/file.txt"} {
		assert.NoError(t, os.WriteFile(name, []byte("1\nx\n3\nx\n5\n"), 0644))
	}

	g := &git{repoRoot: dir}
	expected := map[string][]int{"plain.txt": {2, 4}, "b/file.txt": {2, 4}}
	for _, config := range [][]string{
		{"diff.mnemonicPrefix", "true"},
		{"diff.noprefix", "true"},
		{"diff.interHunkContext", "5"},
	} {
		t.Run(config[0], func(t *testing.T) {
			run("config", config[0], config[1])
			defer run("config", "--unset", config[0])
			lines, err := g.ChangedLines()
			assert.NoError(t, err)
			assert.Equal(t, expected, lines)
		})
	}
}

func TestChangedFileNames(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not found")
	}
	dir := t.TempDir()
	t.Chdir(dir)
	run := func(args ...string) {
		t.Helper()
		args = append([]string{"-c", "user.name=test", "-c", "user.email=test@please.build", "-c", "commit.gpgsign=false"}, args...)
		out, err := exec.Command("git", args...).CombinedOutput()
		assert.NoError(t, err, string(out))
	}
	write := func(name, contents string) {
		t.Helper()
		assert.NoError(t, os.WriteFile(name, []byte(contents), 0644))
	}

	run("init", "-q")
	run("config", "core.quotePath", "true")
	run("config", "diff.renames", "true")
	write("plain.txt", "1")
	write("caf\u00e9.txt", "1")
	run("add", ".")
	run("commit", "-q", "-m", "first")
	g := &git{repoRoot: dir}
	assert.Empty(t, g.ChangedFiles("", true, ""))

	write("plain.txt", "2")
	write("caf\u00e9.txt", "2")
	write("\u65b0.txt", "1")
	assert.ElementsMatch(t, []string{"caf\u00e9.txt", "plain.txt"}, g.ChangedFiles("", false, ""))
	assert.ElementsMatch(t, []string{"caf\u00e9.txt", "plain.txt", "\u65b0.txt"}, g.ChangedFiles("", true, ""))

	run("add", ".")
	run("commit", "-q", "-m", "second")
	expected := []string{"caf\u00e9.txt", "plain.txt", "\u65b0.txt"}
	assert.ElementsMatch(t, expected, g.ChangedFiles("HEAD~1", true, ""))
	assert.ElementsMatch(t, expected, g.ChangesIn("HEAD", ""))

	// A moved file is reported under its old and its new name.
	run("mv", "plain.txt", "moved.txt")
	expected = []string{"moved.txt", "plain.txt"}
	assert.ElementsMatch(t, expected, g.ChangedFiles("", false, ""))
	run("commit", "-q", "-m", "third")
	assert.ElementsMatch(t, expected, g.ChangedFiles("HEAD~1", false, ""))
	assert.ElementsMatch(t, expected, g.ChangesIn("HEAD", ""))
}

func TestAreIgnored(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not found")
	}
	dir := t.TempDir()
	t.Chdir(dir)
	for _, args := range [][]string{{"init", "-q"}, {"config", "core.quotePath", "true"}} {
		out, err := exec.Command("git", args...).CombinedOutput()
		assert.NoError(t, err, string(out))
	}
	assert.NoError(t, os.WriteFile(".gitignore", []byte("plain.txt\ncaf\u00e9.txt\n\u65b0.txt\ntab\tname.txt\n"), 0644))
	g := &git{repoRoot: dir}

	assert.True(t, g.AreIgnored("plain.txt"))
	assert.True(t, g.AreIgnored("caf\u00e9.txt"))
	assert.True(t, g.AreIgnored("tab\tname.txt"))
	assert.True(t, g.AreIgnored("plain.txt", "caf\u00e9.txt", "\u65b0.txt"))
	assert.False(t, g.AreIgnored("caf\u00e9.txt", "other.txt"))
	assert.Equal(t, []string{"other.txt"}, g.getUnIgnored("caf\u00e9.txt", "other.txt", "\u65b0.txt"))
}
