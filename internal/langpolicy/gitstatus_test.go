package langpolicy

import "testing"

func TestParseNameStatus(t *testing.T) {
	out := "A\tinternal/x/a.go\nM\tscripts/deploy.sh\nR100\told.py\tnew.py\n\n"
	got := ParseNameStatus(out)
	want := []File{
		{"internal/x/a.go", Added},
		{"scripts/deploy.sh", Modified},
		{"new.py", Renamed}, // a rename reports the new path with status Renamed
	}
	requireFiles(t, got, want)
}

// requireFiles checks got against want, file by file.
func requireFiles(t *testing.T, got, want []File) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("got %d files, want %d: %+v", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("file %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}
