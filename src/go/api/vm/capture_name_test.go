package vm

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"phenix/util/file"
)

// captureNameFiles lists files as an experiment's files, or fails with err.
type captureNameFiles struct {
	file.ClusterFiles

	files file.Files
	err   error
}

func (f captureNameFiles) GetExperimentFiles(string, string) (file.Files, error) {
	return f.files, f.err
}

// useCaptureNameFiles makes files the experiment's files until the test ends.
func useCaptureNameFiles(t *testing.T, files captureNameFiles) {
	t.Helper()

	original := file.DefaultClusterFiles
	t.Cleanup(func() { file.DefaultClusterFiles = original }) //nolint:reassign // restore test double

	file.DefaultClusterFiles = files //nolint:reassign // install test double
}

// A capture is named after the second it starts, and takes the lowest free _<n> when a capture of that name exists,
// since minimega truncates an existing capture file.
func TestCaptureNameSkipsTakenNames(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 3, 14, 5, 9, 0, time.UTC)

	tests := map[string]struct {
		taken []string
		want  string
	}{
		"free":               {want: "k2_0_20261203_140509.pcap"},
		"taken once":         {taken: []string{"k2_0_20261203_140509"}, want: "k2_0_20261203_140509_1.pcap"},
		"taken with _1":      {taken: []string{"k2_0_20261203_140509", "k2_0_20261203_140509_1"}, want: "k2_0_20261203_140509_2.pcap"},
		"other second taken": {taken: []string{"k2_0_20261203_140508"}, want: "k2_0_20261203_140509.pcap"},
		"only _1 taken":      {taken: []string{"k2_0_20261203_140509_1"}, want: "k2_0_20261203_140509.pcap"},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			taken := func(n string) bool { return slices.Contains(tt.taken, n) }

			if got := captureName("k2", 0, now, taken); got != tt.want {
				t.Errorf("captureName(k2, 0, %s) = %q, want %q", now, got, tt.want)
			}
		})
	}
}

// The names taken are the pcap and pcapng files at the top of the experiment's files directory.
func TestTakenCaptureNamesListsTheExperimentCaptures(t *testing.T) {
	useCaptureNameFiles(t, captureNameFiles{files: file.Files{
		{Name: "k2_0_20261203_140509.pcapng", Path: "k2_0_20261203_140509.pcapng"},
		{Name: "k1_1_20261203_140509.PCAP", Path: "k1_1_20261203_140509.PCAP"},
		{Name: "k3_0_20261203_140509.txt", Path: "k3_0_20261203_140509.txt"},
		{Name: "k4_0_20261203_140509.pcap", Path: "scorch/1/k4_0_20261203_140509.pcap"},
	}})

	taken := takenCaptureNames(context.Background(), "e2e-name")

	for name, want := range map[string]bool{
		"k2_0_20261203_140509": true,
		"k1_1_20261203_140509": true,
		"k3_0_20261203_140509": false,
		"k4_0_20261203_140509": false,
		"k2_0_20261203_140510": false,
	} {
		if got := taken(name); got != want {
			t.Errorf("takenCaptureNames: taken(%q) = %t, want %t", name, got, want)
		}
	}
}

// A listing that fails takes no names, so the captures still start.
func TestTakenCaptureNamesWithoutAListing(t *testing.T) {
	useCaptureNameFiles(t, captureNameFiles{err: errors.New("mesh down")})

	if taken := takenCaptureNames(context.Background(), "e2e-name"); taken("k2_0_20261203_140509") {
		t.Error("takenCaptureNames with a failed listing reports a name taken")
	}
}
