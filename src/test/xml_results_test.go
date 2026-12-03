package test

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/thought-machine/please/src/core"
)

func TestParseJUnitXMLResultsOneSuccessfulTest(t *testing.T) {
	sample := bytes.NewBufferString("<testcase name=\"case\" time=\"0.5\"></testcase>").Bytes()
	testSuites, err := parseJUnitXMLTestResults(sample)
	if err != nil {
		t.Fatal(err)
	}
	assert.Equal(t, 1, len(testSuites.TestSuites))
	assert.Equal(t, 500*time.Millisecond, testSuites.TestSuites[0].Duration)

	testSuite := testSuites.TestSuites[0]

	assert.Equal(t, 1, len(testSuite.TestCases))
	assert.Equal(t, 500*time.Millisecond, testSuite.Duration)

	testCase := testSuite.TestCases[0]

	assert.NotNil(t, testCase.Success())
	assert.Equal(t, 500*time.Millisecond, testCase.Duration())
}

func TestParseJUnitXMLResultsFailureDuration(t *testing.T) {
	sample := []byte(`<testcase name="case" time="0.5"><failure message="boom" type="AssertionError"></failure></testcase>`)
	testSuites, err := parseJUnitXMLTestResults(sample)
	assert.NoError(t, err)
	assert.Equal(t, 1, len(testSuites.TestSuites))
	testCase := testSuites.TestSuites[0].TestCases[0]
	assert.Nil(t, testCase.Success())
	assert.Equal(t, 500*time.Millisecond, testCase.Duration())
}

func TestUpload(t *testing.T) {
	results := map[string][]byte{}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer r.Body.Close()
		b, err := io.ReadAll(r.Body)
		assert.NoError(t, err)
		results[r.URL.Path] = b
	}))
	target := xmlTestScenario()

	err := uploadResults(target, s.URL+"/results", false, false)
	assert.NoError(t, err)
	assert.Equal(t, expected, string(results["/results"]))

	err = uploadResults(target, s.URL+"/results_success_output", false, true)
	assert.NoError(t, err)
	assert.Equal(t, expectedWithSuccessOutput, string(results["/results_success_output"]))
}

func TestUploadGzipped(t *testing.T) {
	results := map[string][]byte{}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer r.Body.Close()
		body, err := gzip.NewReader(r.Body)
		assert.NoError(t, err)
		b, err := io.ReadAll(body)
		assert.NoError(t, err)
		results[r.URL.Path] = b
	}))

	target := xmlTestScenario()

	err := uploadResults(target, s.URL+"/results", true, false)
	assert.NoError(t, err)
	assert.Equal(t, []byte(expected), results["/results"])
}

func xmlTestScenario() *core.BuildTarget {
	target := core.NewBuildTarget(core.ParseBuildLabel("//src/core:lock_test", ""))
	duration := 500 * time.Millisecond
	target.Test = new(core.TestFields)
	target.Test.Results = &core.TestSuite{
		Package:  "src.core",
		Name:     "lock_test",
		Duration: 1 * time.Second,
		TestCases: core.TestCases{
			{
				ClassName: "src.core.lock_test",
				Name:      "TestAcquireRepoLock",
				Executions: []core.TestExecution{
					{
						Duration: duration,
						Failure:  &core.TestResultFailure{},
						Stdout:   "failure out",
					},
					{
						Duration: duration,
						Stdout:   "success out",
					},
				},
			},
			{
				ClassName: "src.core.lock_test",
				Name:      "TestReadLastOperationFailure",
				Executions: []core.TestExecution{
					{
						Duration: duration,
						Failure:  &core.TestResultFailure{},
						Stdout:   "failure out",
					},
				},
			},
			{
				ClassName: "src.core.lock_test",
				Name:      "TestReadLastOperation",
				Executions: []core.TestExecution{
					{
						Duration: duration,
						Stdout:   "out",
					},
				},
			},
		},
	}
	return target
}

const expected = `<testsuites name="//src/core:lock_test" time="1">
    <testsuite name="lock_test" tests="3" failures="1" package="src.core" time="1">
        <properties></properties>
        <testcase name="TestAcquireRepoLock" classname="src.core.lock_test" time="0.5">
            <flakyFailure type="">
                <system-out>failure out</system-out>
            </flakyFailure>
        </testcase>
        <testcase name="TestReadLastOperationFailure" classname="src.core.lock_test" time="0.5">
            <failure type=""></failure>
            <system-out>failure out</system-out>
        </testcase>
        <testcase name="TestReadLastOperation" classname="src.core.lock_test" time="0.5"></testcase>
    </testsuite>
</testsuites>`

const expectedWithSuccessOutput = `<testsuites name="//src/core:lock_test" time="1">
    <testsuite name="lock_test" tests="3" failures="1" package="src.core" time="1">
        <properties></properties>
        <testcase name="TestAcquireRepoLock" classname="src.core.lock_test" time="0.5">
            <flakyFailure type="">
                <system-out>failure out</system-out>
            </flakyFailure>
            <system-out>success out</system-out>
        </testcase>
        <testcase name="TestReadLastOperationFailure" classname="src.core.lock_test" time="0.5">
            <failure type=""></failure>
            <system-out>failure out</system-out>
        </testcase>
        <testcase name="TestReadLastOperation" classname="src.core.lock_test" time="0.5">
            <system-out>out</system-out>
        </testcase>
    </testsuite>
</testsuites>`

func TestSerialiseResults(t *testing.T) {
	graph := core.NewGraph()
	graph.AddTarget(xmlTestScenario())
	// This has the same package & name as the one above, so should get collapsed into the same test suite.
	duplicate := xmlTestScenario()
	duplicate.Label = core.ParseBuildLabel("///subrepo//src/core:lock_test", "")
	graph.AddTarget(duplicate)
	other := xmlTestScenario()
	other.Label = core.ParseBuildLabel("//src/core:other_test", "")
	other.Test.Results.Name = "other_test"
	graph.AddTarget(other)
	// Non-test targets and tests without results shouldn't appear
	graph.AddTarget(core.NewBuildTarget(core.ParseBuildLabel("//src/core:core", "")))
	noResults := core.NewBuildTarget(core.ParseBuildLabel("//src/core:no_results_test", ""))
	noResults.Test = new(core.TestFields)
	graph.AddTarget(noResults)

	var buf bytes.Buffer
	assert.NoError(t, serialiseResults(&buf, graph, false))
	assert.True(t, bytes.HasPrefix(buf.Bytes(), []byte(`<testsuites time="3">`)))

	suites, err := parseJUnitXMLTestResults(buf.Bytes())
	assert.NoError(t, err)
	assert.Equal(t, 2, len(suites.TestSuites))
	lockTest := suites.TestSuites[0]
	assert.Equal(t, "lock_test", lockTest.Name)
	assert.Equal(t, 2*len(xmlTestScenario().Test.Results.TestCases), len(lockTest.TestCases))
	assert.Equal(t, 2*time.Second, lockTest.Duration)
	assert.Equal(t, "other_test", suites.TestSuites[1].Name)
	// Output of failures should be preserved, but not of successes.
	assert.Equal(t, "", lockTest.TestCases[0].Success().Stdout)
	assert.Equal(t, "failure out", lockTest.TestCases[1].Executions[0].Stdout)

	// Should be equivalent to serialising the individual results.
	buf.Reset()
	graph = core.NewGraph()
	graph.AddTarget(xmlTestScenario())
	assert.NoError(t, serialiseResults(&buf, graph, true))
	assert.Equal(t, `<testsuites time="1">`+strings.TrimPrefix(expectedWithSuccessOutput, `<testsuites name="//src/core:lock_test" time="1">`), buf.String())
}
