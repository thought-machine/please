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
	targets := map[*BuildTarget]targetInfo{}
	populateStampInfo(state, target, targets)
	// This is unintuitive but it's quite a bit faster to build the map with a pointer key,
	// but faster to serialise with a string key, especially since we're sorting keys via Deterministic(true).
	info := &stampInfo{
		Targets: make(map[string]targetInfo, len(targets)),
	}
	for k, v := range targets {
		info.Targets[k.Label.String()] = v
	}
	var buf bytes.Buffer
	// Take a guess at sizing. 200 bytes per target is reasonable empirically.
	buf.Grow(len(info.Targets) * 200)
	// Encoding options here mostly mimic v1 encoding/json's behaviour and/or are more efficient
	enc := jsontext.NewEncoder(&buf, json.JoinOptions(
		jsontext.WithIndent("  "),
		json.Deterministic(true),
		jsontext.AllowInvalidUTF8(true),
		jsontext.AllowDuplicateNames(true),
		json.WithMarshalers(json.MarshalToFunc(func(enc *jsontext.Encoder, t *BuildTarget) error {
			return enc.WriteToken(jsontext.String(t.Label.String()))
		})),
	))
	json.MarshalEncode(enc, info)
	// Trim the trailing newline so we match exactly what encoding/json v1 used to emit (so we don't change hashes)
	return bytes.TrimSuffix(buf.Bytes(), []byte{'\n'})
}

func populateStampInfo(state *BuildState, target *BuildTarget, targets map[*BuildTarget]targetInfo) {
	accepted, _ := target.CheckLicences(state.Config)
	targets[target] = targetInfo{
		Licences:        target.Licences,
		AcceptedLicence: accepted,
		Labels:          target.Labels,
	}
	for label, dep := range target.Dependencies(state.Graph) {
		if dep == nil {
			log.Fatalf("Can't stamp %s; dependency %s not in build graph", target.Label, label)
		}
		if _, present := targets[dep]; !present {
			populateStampInfo(state, dep, targets)
		}
	}
}

type stampInfo struct {
	Targets map[string]targetInfo `json:"targets"`
}

type targetInfo struct {
	Labels          []string `json:"labels,omitempty"`
	Licences        []string `json:"licences,omitempty"`
	AcceptedLicence string   `json:"accepted_licence,omitempty"`
}
