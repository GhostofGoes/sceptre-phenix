package cmd

import (
	"os"
	"regexp"
	"testing"

	"github.com/google/go-cmp/cmp"
	"gopkg.in/yaml.v3"
)

const (
	composePath          = "../../../docker/docker-compose.yml"
	packagesWorkflowPath = "../../../.github/workflows/packages.yml"
)

// composeDefault matches the ${NAME:-default} that is a whole build argument of the Compose file.
var composeDefault = regexp.MustCompile(`^\$\{\w+:-(.*)\}$`)

// An image that Compose builds has the name of the published one, so it must have the same minimega library and apps.
func TestComposeBuildsTheSourcesOfThePublishedImage(t *testing.T) {
	t.Parallel()

	var workflow struct {
		Env map[string]string `yaml:"env"`
	}

	var compose struct {
		Services struct {
			Phenix struct {
				Build struct {
					Args map[string]string `yaml:"args"`
				} `yaml:"build"`
			} `yaml:"phenix"`
		} `yaml:"services"`
	}

	for path, v := range map[string]any{packagesWorkflowPath: &workflow, composePath: &compose} {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}

		if err := yaml.Unmarshal(b, v); err != nil {
			t.Fatalf("decoding %s: %v", path, err)
		}
	}

	want := map[string]string{
		"MM_IMAGE":    workflow.Env["MM_IMAGE"],
		"MM_MIN_REV":  workflow.Env["MM_REV"],
		"APPS_REPO":   "github.com/" + workflow.Env["APPS_REPOSITORY"],
		"APPS_BRANCH": workflow.Env["APPS_BRANCH"],
	}

	got := make(map[string]string, len(want))

	for name := range want {
		if m := composeDefault.FindStringSubmatch(compose.Services.Phenix.Build.Args[name]); m != nil {
			got[name] = m[1]
		}
	}

	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("default build arguments of the phenix service, against the package workflow, mismatch (-want +got):\n%s", diff)
	}
}
