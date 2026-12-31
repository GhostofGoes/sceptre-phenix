package util

import (
	"strconv"
	"strings"
)

// mountFields is how many fields of a line of /proc/mounts Mount has.
const mountFields = 3

// Mount is an entry of /proc/mounts.
type Mount struct {
	Device string
	Path   string // the mount point
	Type   string // the file system type
}

// ParseMounts returns the entries of data, the content of /proc/mounts, in
// their order. Of several entries with one path, the last is on top.
func ParseMounts(data string) []Mount {
	var mounts []Mount

	for line := range strings.SplitSeq(data, "\n") {
		if fields := strings.Fields(line); len(fields) >= mountFields {
			mounts = append(mounts, Mount{Device: unescapeMount(fields[0]), Path: unescapeMount(fields[1]), Type: fields[2]})
		}
	}

	return mounts
}

// unescapeMount replaces the octal escapes of /proc/mounts, such as \040 for a space, with their characters.
func unescapeMount(field string) string {
	if !strings.Contains(field, `\`) {
		return field
	}

	var b strings.Builder

	for i := 0; i < len(field); i++ {
		if field[i] == '\\' && i+4 <= len(field) {
			if n, err := strconv.ParseUint(field[i+1:i+4], 8, 8); err == nil {
				b.WriteByte(byte(n))

				i += 3

				continue
			}
		}

		b.WriteByte(field[i])
	}

	return b.String()
}
