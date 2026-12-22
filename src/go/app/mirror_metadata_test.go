package app

import (
	"errors"
	"testing"
)

func TestValidateMirrorOVSToken(t *testing.T) {
	t.Parallel()

	for _, value := range []string{"phenix", "br-0", "eth1.100", "mirror", "a_b", "abcdefghijklmno"} {
		t.Run("valid "+value, func(t *testing.T) {
			t.Parallel()

			if err := validateMirrorOVSToken("field", value); err != nil {
				t.Errorf("validateMirrorOVSToken(%q) = %v, want nil", value, err)
			}
		})
	}

	for _, value := range []string{"", "--", "two words", "tab\there", "new\nline", "br0;reboot", "abcdefghijklmnop", "$(id)"} {
		t.Run("invalid "+value, func(t *testing.T) {
			t.Parallel()

			if err := validateMirrorOVSToken("field", value); err == nil {
				t.Errorf("validateMirrorOVSToken(%q) = nil, want an error", value)
			}
		})
	}
}

func TestExtractMirrorMetadataRejectsUnsafeTokens(t *testing.T) {
	t.Parallel()

	_, err := extractMirrorMetadata(map[string]any{"version": "v1", "mirrorBridge": "phenix -- del-br phenix"}, "phenix")
	if err == nil {
		t.Error("extractMirrorMetadata(mirrorBridge with `--`) = nil error, want an error")
	}

	_, err = extractMirrorMetadata(map[string]any{"version": "v1", "mirrorVLAN": "mirror;id"}, "phenix")
	if err == nil {
		t.Error("extractMirrorMetadata(mirrorVLAN with `;`) = nil error, want an error")
	}

	amd, err := extractMirrorMetadata(map[string]any{"version": "v1", "mirrorBridge": "phenix", "mirrorVLAN": "mirror"}, "")
	if err != nil {
		t.Fatalf("extractMirrorMetadata(mirrorBridge phenix) = %v, want nil", err)
	}

	if amd.MirrorBridge != "phenix" {
		t.Errorf("extractMirrorMetadata(mirrorBridge phenix).MirrorBridge = %q, want %q", amd.MirrorBridge, "phenix")
	}

	// VLAN aliases are phenix names, not OVS interface names: no 15-character cap.
	amd, err = extractMirrorMetadata(map[string]any{"version": "v1", "mirrorVLAN": "mirror_capture_net"}, "phenix")
	if err != nil {
		t.Fatalf("extractMirrorMetadata(long mirrorVLAN) = %v, want nil", err)
	}

	if amd.MirrorVLAN != "mirror_capture_net" {
		t.Errorf("extractMirrorMetadata(long mirrorVLAN).MirrorVLAN = %q, want %q", amd.MirrorVLAN, "mirror_capture_net")
	}

	// Defaults are applied before validation, so a bad default bridge is caught.
	amd, err = extractMirrorMetadata(map[string]any{"version": "v1"}, "phenix")
	if err != nil {
		t.Fatalf("extractMirrorMetadata(defaults) = %v, want nil", err)
	}

	if amd.MirrorBridge != "phenix" {
		t.Errorf("extractMirrorMetadata(defaults).MirrorBridge = %q, want %q", amd.MirrorBridge, "phenix")
	}

	if amd.MirrorVLAN != "mirror" {
		t.Errorf("extractMirrorMetadata(defaults).MirrorVLAN = %q, want %q", amd.MirrorVLAN, "mirror")
	}

	_, err = extractMirrorMetadata(map[string]any{"version": "v1"}, "br0 -- del-br br0")
	if err == nil {
		t.Error("extractMirrorMetadata(unsafe default bridge) = nil error, want an error")
	}

	_, err = extractMirrorHostMetadata(map[string]any{"hilInterfaces": []any{"eth1", "eth2 eth3"}})
	if err == nil {
		t.Error("extractMirrorHostMetadata(hilInterfaces with a space) = nil error, want an error")
	}
}

func TestExtractMirrorMetadataValidatesTapName(t *testing.T) {
	t.Parallel()

	amd, err := extractMirrorMetadata(map[string]any{"version": "v1", "tapName": "guarded-mirror"}, "phenix")
	if err != nil {
		t.Fatalf("extractMirrorMetadata(tapName guarded-mirror) = %v, want nil", err)
	}

	if amd.TapName != "guarded-mirror" {
		t.Errorf("extractMirrorMetadata(tapName guarded-mirror).TapName = %q, want %q", amd.TapName, "guarded-mirror")
	}

	_, err = extractMirrorMetadata(map[string]any{"version": "v1", "tapName": "bad name"}, "phenix")
	if err == nil {
		t.Error("extractMirrorMetadata(tapName with a space) = nil error, want an error")
	}

	_, err = extractMirrorMetadata(map[string]any{"version": "v1", "tapName": ""}, "phenix")
	if err == nil {
		t.Error("extractMirrorMetadata(empty tapName) = nil error, want an error")
	}
}

// A tap name is a key of the v1 metadata. For metadata of another version, the error says that the key needs
// version v1. It said that the tap name was empty.
func TestExtractMirrorMetadataTapNameNeedsV1(t *testing.T) {
	t.Parallel()

	tests := map[string]map[string]any{
		"no version":                 {"tapName": "capture"},
		"version v0":                 {"version": "v0", "tapName": "capture", "directGRE": map[string]any{}},
		"a version that is a number": {"version": 1, "tapName": "capture"},
	}

	for name, data := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			if _, err := extractMirrorMetadata(data, "phenix"); !errors.Is(err, errMirrorTapNameVersion) {
				t.Errorf("extractMirrorMetadata(%v) error = %v, want %v", data, err, errMirrorTapNameVersion)
			}
		})
	}
}

// The decode of the metadata reads the tap name key in any letter case, and so do the checks of the tap name. A
// key such as tapname skipped them.
func TestExtractMirrorMetadataChecksTapNameInAnyLetterCase(t *testing.T) {
	t.Parallel()

	amd, err := extractMirrorMetadata(map[string]any{"version": "v1", "TapName": "capture"}, "phenix")
	if err != nil || amd.TapName != "capture" {
		t.Errorf("extractMirrorMetadata(TapName capture) = %q, %v, want capture, nil", amd.TapName, err)
	}

	_, err = extractMirrorMetadata(map[string]any{"version": "v1", "tapname": "a b -- x"}, "phenix")
	if err == nil {
		t.Error("extractMirrorMetadata(tapname with spaces) error = nil, want an error")
	}

	_, err = extractMirrorMetadata(map[string]any{"tapname": "capture"}, "phenix")
	if !errors.Is(err, errMirrorTapNameVersion) {
		t.Errorf("extractMirrorMetadata(tapname without a version) error = %v, want %v", err, errMirrorTapNameVersion)
	}
}

func TestMirrorUpgradeLeavesTapNameUnset(t *testing.T) {
	t.Parallel()

	amd, err := extractMirrorMetadata(map[string]any{"version": "v0", "directGRE": map[string]any{}}, "phenix")
	if err != nil {
		t.Fatalf("extractMirrorMetadata(v0) = %v, want nil", err)
	}

	if amd.TapName != "" {
		t.Errorf("extractMirrorMetadata(v0).TapName = %q, want empty", amd.TapName)
	}
}

func TestCountMirrors(t *testing.T) {
	t.Parallel()

	for out, want := range map[string]int{
		"[]":                       0,
		" [] \n":                   0,
		"[1b2c]":                   1,
		"[1b2c, 3d4e]":             2,
		"[1b2c,3d4e,5f60]":         3,
		"[1b2c, 3d4e, 5f60, 7182]": 4,
	} {
		if got, err := countMirrors(out); err != nil || got != want {
			t.Errorf("countMirrors(%q) = %d, %v, want %d, nil", out, got, err, want)
		}
	}

	for _, out := range []string{"", "ovs-vsctl: no row", "1b2c, 3d4e"} {
		if _, err := countMirrors(out); !errors.Is(err, errMirrorList) {
			t.Errorf("countMirrors(%q) = %v, want %v", out, err, errMirrorList)
		}
	}
}
