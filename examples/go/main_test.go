package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestAddAnnotation(t *testing.T) {
	// Input JSON (minimal valid structure)
	input := []byte(`{
		"spec": {
			"experimentName": "test-exp"
		},
		"metadata": {
			"existing": "value"
		}
	}`)

	output, err := addAnnotation(input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	var result map[string]any
	if err := json.Unmarshal(output, &result); err != nil {
		t.Fatalf("failed to parse output: %v", err)
	}

	// Verify annotation was added
	meta := result["metadata"].(map[string]any)
	annotations := meta["annotations"].(map[string]any)

	if annotations["example-go-processed"] != annotationTrue {
		t.Errorf(
			"expected annotation 'example-go-processed' to be 'true', got %v",
			annotations["example-go-processed"],
		)
	}

	// Verify existing data was preserved
	if meta["existing"] != "value" {
		t.Errorf("expected existing metadata to be preserved")
	}
}

func TestAddAnnotation_MissingMetadata(t *testing.T) {
	input := []byte(`{
		"spec": {
			"experimentName": "test-exp"
		}
	}`)

	output, err := addAnnotation(input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	var result map[string]any
	if err := json.Unmarshal(output, &result); err != nil {
		t.Fatalf("failed to parse output: %v", err)
	}

	meta, ok := result["metadata"].(map[string]any)
	if !ok {
		t.Fatal("expected metadata to be created")
	}

	annotations, ok := meta["annotations"].(map[string]any)
	if !ok {
		t.Fatal("expected annotations to be created")
	}

	if annotations["example-go-processed"] != annotationTrue {
		t.Errorf(
			"expected annotation 'example-go-processed' to be 'true', got %v",
			annotations["example-go-processed"],
		)
	}
}

// The app reads the experiment as phenix sends it: a JSON object with the keys metadata, spec, and status, with
// the keys hosts and vms when phenix knows them, and with no apiVersion or kind.
func TestReadsExperimentFromPhenix(t *testing.T) {
	if os.Getenv("TEST_PHENIX_INPUT") == "1" {
		os.Args = []string{"app", stageRunning} //nolint:reassign // test pattern
		main()
		return
	}

	cmd := exec.Command(os.Args[0], "-test.run=TestReadsExperimentFromPhenix")
	cmd.Env = append(os.Environ(), "TEST_PHENIX_INPUT=1", "PHENIX_LOG_FILE=stderr")
	cmd.Stdin = strings.NewReader(
		`{"metadata": {"name": "test"}, "spec": {"experimentName": "test", "baseDir": "/tmp/test"}, ` +
			`"status": {"startTime": ""}, "hosts": [{"name": "compute1"}], "vms": [{"name": "vm1"}]}`,
	)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		t.Fatalf("process ran with err %v, stderr: %s", err, stderr.String())
	}

	if !strings.Contains(stderr.String(), `"experiment":"test"`) {
		t.Errorf("expected the experiment name in the log, got: %s", stderr.String())
	}

	// the test binary prints its own result after the JSON of the app
	var result map[string]any
	if err := json.NewDecoder(&stdout).Decode(&result); err != nil {
		t.Fatalf("stdout does not start with valid JSON: %v", err)
	}

	if _, ok := result["spec"].(map[string]any); !ok {
		t.Errorf("expected the spec of the experiment on stdout, got: %v", result)
	}
}

// The app stops with an error for an input that has no experiment spec.
func TestStopsWithoutSpec(t *testing.T) {
	if os.Getenv("TEST_NO_SPEC") == "1" {
		os.Args = []string{"app", stageRunning} //nolint:reassign // test pattern
		main()
		return
	}

	for _, input := range []string{`{}`, `{"metadata": {"name": "test"}}`, `{"spec": null}`, `null`} {
		t.Run(input, func(t *testing.T) {
			cmd := exec.Command(os.Args[0], "-test.run=TestStopsWithoutSpec")
			cmd.Env = append(os.Environ(), "TEST_NO_SPEC=1", "PHENIX_LOG_FILE=stderr")
			cmd.Stdin = strings.NewReader(input)
			var stderr bytes.Buffer
			cmd.Stderr = &stderr

			err := cmd.Run()
			var exitErr *exec.ExitError
			if !errors.As(err, &exitErr) || exitErr.Success() {
				t.Fatalf("process ran with err %v, want exit status 1", err)
			}

			if !strings.Contains(stderr.String(), `"msg":"input JSON has no experiment spec"`) {
				t.Errorf("expected log message 'input JSON has no experiment spec', got: %s", stderr.String())
			}
		})
	}
}

func TestPanicRecovery(t *testing.T) {
	if os.Getenv("TEST_PANIC_RECOVERY") == "1" {
		os.Args = []string{"app", "panic"} //nolint:reassign // test pattern
		main()
		return
	}

	cmd := exec.Command(os.Args[0], "-test.run=TestPanicRecovery")
	cmd.Env = append(os.Environ(), "TEST_PANIC_RECOVERY=1")
	cmd.Stdin = strings.NewReader(
		`{"metadata": {"name": "test"}, "spec": {"experimentName": "test"}, "status": {}}`,
	)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr

	err := cmd.Run()
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && !exitErr.Success() {
		// Expected exit code 1 (from os.Exit(1) in recovery)
	} else {
		t.Fatalf("process ran with err %v, want exit status 1", err)
	}

	output := stderr.String()
	if !strings.Contains(output, `"msg":"application panicked"`) {
		t.Errorf("expected log message 'application panicked', got: %s", output)
	}
	if !strings.Contains(output, `"traceback":`) {
		t.Errorf("expected traceback field in log, got: %s", output)
	}
}

func TestLogLevelDebug(t *testing.T) {
	if os.Getenv("TEST_LOG_LEVEL_DEBUG") == "1" {
		os.Args = []string{"app", stageRunning} //nolint:reassign // test pattern
		main()
		return
	}

	cmd := exec.Command(os.Args[0], "-test.run=TestLogLevelDebug")
	cmd.Env = append(os.Environ(), "TEST_LOG_LEVEL_DEBUG=1", "PHENIX_LOG_LEVEL=DEBUG")
	cmd.Stdin = strings.NewReader(
		`{"metadata": {"name": "test"}, "spec": {"experimentName": "test"}, "status": {}}`,
	)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr

	err := cmd.Run()
	if err != nil {
		t.Fatalf("process ran with err %v", err)
	}

	output := stderr.String()
	if !strings.Contains(output, `"msg":"detailed debug info"`) {
		t.Errorf("expected log message 'detailed debug info', got: %s", output)
	}
	if !strings.Contains(output, `"level":"DEBUG"`) {
		t.Errorf("expected level DEBUG, got: %s", output)
	}
}

func TestLogJSONFormat(t *testing.T) {
	if os.Getenv("TEST_LOG_JSON") == "1" {
		os.Args = []string{"app", stageRunning} //nolint:reassign // test pattern
		main()
		return
	}

	cmd := exec.Command(os.Args[0], "-test.run=TestLogJSONFormat")
	cmd.Env = append(os.Environ(), "TEST_LOG_JSON=1")
	cmd.Stdin = strings.NewReader(
		`{"metadata": {"name": "test"}, "spec": {"experimentName": "test"}, "status": {}}`,
	)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		t.Fatalf("process ran with err %v", err)
	}

	scanner := bufio.NewScanner(&stderr)
	for scanner.Scan() {
		line := scanner.Bytes()
		var entry map[string]any
		if err := json.Unmarshal(line, &entry); err != nil {
			t.Errorf("log line is not valid JSON: %s", line)
		}

		if _, ok := entry["level"]; !ok {
			t.Errorf("log line missing required 'level' field: %s", line)
		}
	}
}

func TestLogFile(t *testing.T) {
	if os.Getenv("TEST_LOG_FILE") == "1" {
		os.Args = []string{"app", stageRunning} //nolint:reassign // test pattern
		main()
		return
	}

	tmpFile, err := os.CreateTemp(t.TempDir(), "phenix-test-log")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(tmpFile.Name())
	tmpFile.Close()

	cmd := exec.Command(os.Args[0], "-test.run=TestLogFile")
	cmd.Env = append(os.Environ(), "TEST_LOG_FILE=1", "PHENIX_LOG_FILE="+tmpFile.Name())
	cmd.Stdin = strings.NewReader(
		`{"metadata": {"name": "test"}, "spec": {"experimentName": "test"}, "status": {}}`,
	)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		t.Fatalf("process ran with err %v", err)
	}

	content, err := os.ReadFile(tmpFile.Name())
	if err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(string(content), `"msg":"running application logic"`) {
		t.Errorf("expected log message in file, got: %s", string(content))
	}
}
