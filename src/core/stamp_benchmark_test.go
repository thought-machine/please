package core

import (
	"fmt"
	"math/rand"
	"testing"
)

func BenchmarkStampFile(b *testing.B) {
	for _, n := range []int{10, 100, 1000, 10000} {
		state, root := createStampGraph(n)
		b.Run(fmt.Sprintf("%dTargets", n), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				StampFile(state, root)
			}
		})
	}
}

// createStampGraph creates a graph of n targets where every target is transitively reachable
// from the returned root. Each target depends on its predecessor plus a couple of random
// earlier targets, so there's a reasonable amount of shared (diamond) dependencies.
// Some targets have labels and licences so the output isn't trivially empty.
func createStampGraph(n int) (*BuildState, *BuildTarget) {
	state := NewDefaultBuildState()
	// Accept all the licences we use; a real build would have failed if any were unaccepted or rejected.
	state.Config.Licences.Accept = []string{"mit", "bsd-2-clause", "apache-2.0"}
	r := rand.New(rand.NewSource(42)) // Make sure it does the same thing every time.
	licences := []string{"mit", "bsd-2-clause", "apache-2.0"}

	targets := make([]*BuildTarget, n)
	for i := range targets {
		// Labels are deliberately realistically long (cf. third-party Go targets in a real repo).
		// Short ones (<32 bytes) understate the cost of building strings from them.
		t := NewBuildTarget(BuildLabel{
			PackageName: fmt.Sprintf("third_party/go/github.com_example-org_some-module%d", i/10),
			Name:        fmt.Sprintf("_some-module%d#import_config", i),
		})
		if i%2 == 0 {
			t.AddLabel("go")
		}
		if i%5 == 0 {
			t.AddLabel(fmt.Sprintf("go_get:github.com/example/mod%d", i))
			t.AddLicence(licences[r.Intn(len(licences))])
		}
		if i > 0 {
			t.AddDependency(targets[i-1].Label)
			for j := 0; j < 2; j++ {
				if dep := targets[r.Intn(i)].Label; !t.HasDependency(dep) {
					t.AddDependency(dep)
				}
			}
		}
		state.Graph.AddTarget(t)
		targets[i] = t
	}
	return state, targets[n-1]
}
