package core

import (
	"testing"
)

// Assigning to this forces the result to escape to the heap, as it would in most real callers
// (e.g. when it's stored in a map or struct). Otherwise the compiler may inline String() and
// build short results in a stack buffer, which would understate the cost.
var labelStringResult string

func BenchmarkBuildLabelString(b *testing.B) {
	for _, tc := range []struct {
		Name  string
		Label BuildLabel
	}{
		// Under 32 bytes, so a non-escaping concatenation could fit in a stack buffer.
		{"Short", BuildLabel{PackageName: "src/core", Name: "core"}},
		// Realistic length for a third-party target; well over 32 bytes.
		{"Long", BuildLabel{PackageName: "third_party/go/github.com_example-org_some-module", Name: "_some-module#import_config"}},
		// Subrepo labels have an extra component to concatenate.
		{"Subrepo", BuildLabel{Subrepo: "third_party/go/cloud.google.com_go_compute_metadata", PackageName: "", Name: "_metadata#modinfo"}},
		{"SubrepoWithPackage", BuildLabel{Subrepo: "go", PackageName: "tools", Name: "please_go"}},
		// Pseudo-label for all targets in all subpackages (i.e. //src/...).
		{"AllSubpackages", BuildLabel{PackageName: "src/core", Name: "..."}},
	} {
		b.Run(tc.Name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				labelStringResult = tc.Label.String()
			}
		})
	}
}
