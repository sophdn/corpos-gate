package langpolicy

import "strings"

// ParseNameStatus turns `git diff --name-status` output into files with an
// Added/Modified/Renamed status. A rename (Rxxx, reported when the diff runs
// with rename detection) reports the file at its new path with status Renamed;
// its tracked source means it is not new content. Anything else that is not a
// Modification (A, C, T) is treated as Added — the conservative choice, since a
// newly-present file is the drift trigger.
func ParseNameStatus(out string) []File {
	var files []File
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		st := Added
		switch {
		case strings.HasPrefix(fields[0], "M"):
			st = Modified
		case strings.HasPrefix(fields[0], "R"):
			st = Renamed
		}
		files = append(files, File{Path: fields[len(fields)-1], Status: st})
	}
	return files
}
