package core

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
)

// StampFile returns the contents of a stamp file, that is the data that would be written for
// a target that is marked stamp=True.
// This file contains information about its transitive dependencies that can be used to
// embed information into the output (for example information from labels or licences).
func StampFile(state *BuildState, target *BuildTarget) []byte {
	info := &stampInfo{
		Targets: map[BuildLabel]targetInfo{},
	}
	populateStampInfo(state, target, info)
	var buf bytes.Buffer
	// Encoding options here mostly mimic v1 encoding/json's behaviour and/or are more efficient
	enc := jsontext.NewEncoder(&buf, json.JoinOptions(
		jsontext.WithIndent("  "),
		json.Deterministic(true),
		jsontext.AllowInvalidUTF8(true),
		jsontext.AllowDuplicateNames(true),
	))
	json.MarshalEncode(enc, info)
	return buf.Bytes()
}

func populateStampInfo(state *BuildState, target *BuildTarget, info *stampInfo) {
	accepted, _ := target.CheckLicences(state.Config)
	info.Targets[target.Label] = targetInfo{
		Licences:        target.Licences,
		AcceptedLicence: accepted,
		Labels:          target.Labels,
	}
	deps, unresolved := target.Dependencies(state.Graph)
	if len(unresolved) > 0 {
		log.Fatalf("Can't stamp %s; dependencies not in build graph: %s", target.Label, unresolved)
	}
	for _, dep := range deps {
		if _, present := info.Targets[dep.Label]; !present {
			populateStampInfo(state, dep, info)
		}
	}
}

type stampInfo struct {
	Targets map[BuildLabel]targetInfo `json:"targets"`
}

type targetInfo struct {
	Labels          []string `json:"labels,omitempty"`
	Licences        []string `json:"licences,omitempty"`
	AcceptedLicence string   `json:"accepted_licence,omitempty"`
}
