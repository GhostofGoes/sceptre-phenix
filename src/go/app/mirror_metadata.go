package app

import (
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/mitchellh/mapstructure"
)

const (
	// ovsMirrorLimit is the number of mirrors per bridge that Open vSwitch applies.
	ovsMirrorLimit = 32

	// mirrorKind tags the mirrors of this app, so that phenix counts them for the experiment.
	mirrorKind = "app-mirror"
)

var (
	errMirrorBudget = errors.New("no Open vSwitch mirror left")
	errMirrorList   = errors.New("unreadable Open vSwitch mirror list")
)

// countMirrors returns the number of rows in the output of `ovs-vsctl get
// bridge <name> mirrors`, such as `[]` or `[uuid1, uuid2]`.
func countMirrors(out string) (int, error) {
	text := strings.TrimSpace(out)
	if !strings.HasPrefix(text, "[") || !strings.HasSuffix(text, "]") {
		return 0, fmt.Errorf("%w: %q", errMirrorList, out)
	}

	count := 0

	for row := range strings.SplitSeq(text[1:len(text)-1], ",") {
		if strings.TrimSpace(row) != "" {
			count++
		}
	}

	return count, nil
}

// mirrorOVSTokenRegex matches a single safe token for interpolation into ovs-vsctl
// commands run on cluster hosts. Bridge and interface names are capped at 15
// characters (IFNAMSIZ); VLAN aliases are phenix names with no such cap.
var (
	mirrorOVSTokenRegex  = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,15}$`)
	mirrorVLANAliasRegex = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)
	// mirrorExpNameRegex has the characters of config.NameRegex in phenix/api/config.
	mirrorExpNameRegex = regexp.MustCompile(`^[A-Za-z0-9_@.-]+$`)
)

// errMirrorTapNameVersion is wrapped by the error for a tap name in metadata that is not v1 metadata.
var errMirrorTapNameVersion = errors.New("tapName in mirror app metadata needs `version: v1`")

// validateMirrorOVSToken ensures a metadata-provided value is a single, safe token
// before it gets interpolated into an ovs-vsctl command. It explicitly rejects
// whitespace and the `--` command separator on top of the allowlist regex.
func validateMirrorOVSToken(field, value string) error {
	return validateMirrorToken(field, value, mirrorOVSTokenRegex)
}

func validateMirrorToken(field, value string, re *regexp.Regexp) error {
	if value == "--" || strings.ContainsAny(value, " \t\r\n") || !re.MatchString(value) {
		return fmt.Errorf(
			"invalid %s %q in mirror app metadata: must match %s and must not be `--`",
			field,
			value,
			re,
		)
	}

	return nil
}

// mirrorMetadataVersion returns the version that the app or host metadata names, or v0.
func mirrorMetadataVersion(md map[string]any) string {
	val, ok := md["version"]
	if ok {
		version, typeOk := val.(string)
		if typeOk {
			return version
		}
	}

	return "v0"
}

// mirrorHasKey tells if data has key in any letter case.
func mirrorHasKey(data map[string]any, key string) bool {
	for name := range data {
		if strings.EqualFold(name, key) {
			return true
		}
	}

	return false
}

// extractMirrorMetadata decodes the app metadata, applies defaults (defaultBridge is
// the experiment's default bridge) and validates the result, so a defaulted
// value is checked like one from the scenario.
func extractMirrorMetadata(data map[string]any, defaultBridge string) (MirrorAppMetadataV1, error) {
	var (
		amd     MirrorAppMetadataV1
		version = mirrorMetadataVersion(data)
	)

	switch version {
	case "v0":
		var md MirrorAppMetadata

		err := mapstructure.Decode(data, &md)
		if err != nil {
			return amd, fmt.Errorf("decoding app metadata: %w", err)
		}

		amd.Upgrade(md)
	case "v1":
		err := mapstructure.Decode(data, &amd)
		if err != nil {
			return amd, fmt.Errorf("decoding app metadata: %w", err)
		}
	}

	amd.Init()

	if amd.MirrorBridge == "" {
		amd.MirrorBridge = defaultBridge
	}

	err := validateMirrorOVSToken("mirrorBridge", amd.MirrorBridge)
	if err != nil {
		return amd, err
	}

	err = validateMirrorToken("mirrorVLAN", amd.MirrorVLAN, mirrorVLANAliasRegex)
	if err != nil {
		return amd, err
	}

	// the decode reads a key in any letter case, so this check does too
	if mirrorHasKey(data, "tapName") {
		// only the v1 metadata has a tap name, so the decode of another version does not read the key
		if version != "v1" {
			found := "no `version` key"
			if value, ok := data["version"]; ok {
				found = fmt.Sprintf("version %v", value)
			}

			return amd, fmt.Errorf("%w: the metadata has %s", errMirrorTapNameVersion, found)
		}

		err = validateMirrorOVSToken("tapName", amd.TapName)
		if err != nil {
			return amd, err
		}
	}

	return amd, nil
}

func extractMirrorHostMetadata(data map[string]any) (MirrorHostMetadata, error) {
	var (
		hmd     MirrorHostMetadata
		version = mirrorMetadataVersion(data)
	)

	//nolint:gocritic // switch for future versions
	switch version {
	case "v0":
		err := mapstructure.Decode(data, &hmd)
		if err != nil {
			return hmd, fmt.Errorf("decoding host metadata: %w", err)
		}
	}

	for _, hil := range hmd.HIL {
		err := validateMirrorOVSToken("hilInterfaces entry", hil)
		if err != nil {
			return hmd, err
		}
	}

	return hmd, nil
}
