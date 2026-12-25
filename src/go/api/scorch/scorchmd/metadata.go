package scorchmd

import (
	"errors"
	"fmt"

	"github.com/mitchellh/mapstructure"

	"phenix/types"
	"phenix/util"
)

var ErrScorchNotConfigured = errors.New("scorch not configured for experiment")

// ErrUndefinedComponent is the error of a run that names a component which the
// components of the scorch app do not define.
var ErrUndefinedComponent = errors.New("component is not defined in the scorch app's components")

// errEmptyRun tells that an item of the SCORCH runs list is empty.
var errEmptyRun = errors.New("scorch run is empty")

func DecodeMetadata(exp *types.Experiment) (ScorchMetadata, error) {
	var (
		ms map[string]any
		md ScorchMetadata
	)

	for _, app := range exp.Apps() {
		if app.Name() == "scorch" {
			ms = util.CopyableMap(app.Metadata()).DeepCopy()

			break
		}
	}

	if ms == nil {
		return md, ErrScorchNotConfigured
	}

	err := mapstructure.Decode(ms, &md)
	if err != nil {
		return md, fmt.Errorf("decoding app metadata: %w", err)
	}

	md.components = make(ComponentSpecMap)

	for _, c := range md.Components {
		md.components[c.Name] = c
	}

	for i, run := range md.Runs {
		if run == nil {
			return md, fmt.Errorf("decoding app metadata: run %d: %w", i, errEmptyRun)
		}

		ensureCount(run)
	}

	return md, nil
}

// Ensure missing run loop counts default to 1.
func ensureCount(run *Loop) {
	if run.Count == 0 {
		run.Count = 1
	}

	if run.Loop != nil {
		ensureCount(run.Loop)
	}
}

// Validate returns the error of the first run that ValidateRun refuses.
func (m ScorchMetadata) Validate() error {
	for id := range m.Runs {
		if err := m.ValidateRun(id); err != nil {
			return err
		}
	}

	return nil
}

// ValidateRun checks that the components define each component that a stage of
// run id, or of one of its nested loops, names. SCORCH would run an undefined
// one as an external component without a type.
func (m ScorchMetadata) ValidateRun(id int) error {
	defined := make(map[string]bool, len(m.Components))

	for _, c := range m.Components {
		defined[c.Name] = true
	}

	where := fmt.Sprintf("scorch run %d", id)

	for loop, depth := m.Runs[id], 1; loop != nil; loop, depth = loop.Loop, depth+1 {
		for _, stage := range []struct {
			name       string
			components []string
		}{
			{"configure", loop.Configure}, {"start", loop.Start}, {"stop", loop.Stop}, {"cleanup", loop.Cleanup},
		} {
			for _, name := range stage.components {
				if !defined[name] {
					return fmt.Errorf("%s: %s stage: %q: %w", where, stage.name, name, ErrUndefinedComponent)
				}
			}
		}

		where = fmt.Sprintf("scorch run %d: loop %d", id, depth)
	}

	return nil
}
