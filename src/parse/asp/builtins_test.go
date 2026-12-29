package asp

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/thought-machine/please/src/core"
)

func TestPackageName(t *testing.T) {
	s := &scope{
		pkg:   &core.Package{Name: "test/package"},
		state: core.NewBuildState(core.DefaultConfiguration()),
	}
	assert.Equal(t, "test/package", packageName(s, []pyObject{pyNone{}, pyNone{}}).String())
	assert.Equal(t, "test/package", packageName(s, []pyObject{pyString(":test"), pyNone{}}).String())
	assert.Equal(t, "foo/bar", packageName(s, []pyObject{pyString("//foo/bar:test"), pyNone{}}).String())
}

func TestGetLabels(t *testing.T) {
	state := core.NewBuildState(core.DefaultConfiguration())

	bottom := core.NewBuildTarget(core.NewBuildLabel("pkg", "bottom"))
	bottom.AddLabel("target:bottom")
	bottom.SetState(core.Built)

	middle := core.NewBuildTarget(core.NewBuildLabel("pkg", "middle"))
	middle.AddDependency(bottom.Label)
	middle.AddLabel("target:middle")
	middle.SetState(core.Built)

	top := core.NewBuildTarget(core.NewBuildLabel("pkg", "top"))
	top.AddDependency(middle.Label)
	top.AddLabel("target:top")
	top.SetState(core.Built)

	state.Graph.AddTarget(bottom)
	state.Graph.AddTarget(middle)
	state.Graph.AddTarget(top)

	s := &scope{state: state, pkg: core.NewPackage("pkg")}
	ls := getLabels(s, []pyObject{pyString(":top"), pyString("target:"), False, True, pyInt(-1)}).(pyList) // transitive=True
	assert.Equal(t, pyList{pyString("bottom"), pyString("middle"), pyString("top")}, ls)
	ls = getLabels(s, []pyObject{pyString(":top"), pyString("target:"), False, None, pyInt(-1)}).(pyList) // maxdepth=-1 (equivalent to above)
	assert.Equal(t, pyList{pyString("bottom"), pyString("middle"), pyString("top")}, ls)

	ls = getLabels(s, []pyObject{pyString(":top"), pyString("target:"), False, False, pyInt(-1)}).(pyList) // transitive=False
	assert.Equal(t, pyList{pyString("top")}, ls)
	ls = getLabels(s, []pyObject{pyString(":top"), pyString("target:"), False, None, pyInt(0)}).(pyList) // maxdepth=0 (equivalent to above)
	assert.Equal(t, pyList{pyString("top")}, ls)

	ls = getLabels(s, []pyObject{pyString(":top"), pyString("target:"), False, None, pyInt(1)}).(pyList) // maxdepth=1
	assert.Equal(t, pyList{pyString("middle"), pyString("top")}, ls)
}

func TestTag(t *testing.T) {
	res := tag(nil, []pyObject{pyString("name"), pyString("foo")})
	assert.Equal(t, res.String(), "_name#foo")

	res = tag(nil, []pyObject{res, pyString("bar")})
	assert.Equal(t, res.String(), "_name#foo_bar")
}

func TestStrFormat(t *testing.T) {
	s := &scope{
		locals: map[string]pyObject{
			"spam": pyString("abc"),
			"eggs": pyString("def"),
		},
	}

	assert.EqualValues(t, "test 123 abc ${wibble} 456 def {wobble}", strFormat(s, []pyObject{
		pyString("test {} {spam} ${wibble} {} {eggs} {wobble}"), pyString("123"), pyString("456"),
	}))
}

func TestStrFormat2(t *testing.T) {
	s := &scope{
		locals: map[string]pyObject{
			"owner":    pyString("please-build"),
			"plugin":   pyString("java-rules"),
			"revision": pyString("v0.3.0"),
		},
	}

	assert.EqualValues(t, "https://github.com/please-build/java-rules/archive/v0.3.0.zip", strFormat(s, []pyObject{
		pyString("https://github.com/{owner}/{plugin}/archive/{revision}.zip"),
	}))
}

func TestStrFormat3(t *testing.T) {
	s := &scope{
		locals: map[string]pyObject{
			"url_base":     pyString("https://please.build/py-wheels"),
			"package_name": pyString("coverage"),
			"version":      pyString("5.5"),
		},
	}

	assert.EqualValues(t, "https://please.build/py-wheels/coverage-5.5-${OS}_${ARCH}.whl", strFormat(s, []pyObject{
		pyString("{url_base}/{package_name}-{version}-${{OS}}_${{ARCH}}.whl"),
	}))
}

func TestStrFormat4(t *testing.T) {
	s := &scope{
		locals: map[string]pyObject{},
	}

	assert.EqualValues(t, `echo "tools/images/please_ubuntu@$please_ubuntu_digest" > $OUT`, strFormat(s, []pyObject{
		pyString(`echo "{}@${}" > $OUT`), pyString("tools/images/please_ubuntu"), pyString("please_ubuntu_digest"),
	}))
}

func TestEnumerate(t *testing.T) {
	l := pyList{pyString("a"), pyString("b")}
	want := pyList{pyList{newPyInt(0), l[0]}, pyList{newPyInt(1), l[1]}}
	assert.Equal(t, want, enumerate(&scope{}, []pyObject{l}))
	assert.Equal(t, want, enumerate(&scope{}, []pyObject{l.Freeze()}))
}

func TestObjLen(t *testing.T) {
	l := pyList{pyInt(1)}
	assert.EqualValues(t, 1, objLen(l))
	assert.EqualValues(t, 1, objLen(l.Freeze()))
	d := pyDict{"1": pyInt(1)}
	assert.EqualValues(t, 1, objLen(d))
	assert.EqualValues(t, 1, objLen(d.Freeze()))
}

func TestSubincludeArgs(t *testing.T) {
	// Test basic parsing of mixed strings and lists of strings.
	args := []pyObject{
		pyString("//src/core:all"),
		pyList{
			pyString("//src/parse:all"), pyString("//src/build:all"),
			pyInt(123), // An integer inside a list should cause an error
		},
	}

	type result struct {
		val string
		err error
	}
	var results []result
	for val, err := range subincludeArgs(args) {
		results = append(results, result{val: val, err: err})
	}

	assert.Len(t, results, 4)
	assert.Equal(t, "//src/core:all", results[0].val)
	assert.Nil(t, results[0].err)
	assert.Equal(t, "//src/parse:all", results[1].val)
	assert.Nil(t, results[1].err)
	assert.Equal(t, "//src/build:all", results[2].val)
	assert.Nil(t, results[2].err)
	// Test for an error when yielding the integer.
	assert.Equal(t, "", results[3].val)
	assert.Error(t, results[3].err)
}
