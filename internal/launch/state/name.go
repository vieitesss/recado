package state

import "strings"

const (
	// TempDirRel is the directory under $HOME where each Subagent's TMPDIR lives.
	TempDirRel = ".cache/recado/tmp"
	// SuffixLen is the number of characters at the end of a Subagent name.
	SuffixLen = 6
	// SuffixAlphabet lists the characters allowed in a Subagent name suffix.
	SuffixAlphabet = "abcdefghijklmnopqrstuvwxyz0123456789"
)

// SubagentSuffix returns the suffix ending a Subagent name.
// It reports false when the name does not end in SuffixLen suffix characters.
func SubagentSuffix(name string) (string, bool) {
	if len(name) < SuffixLen {
		return "", false
	}
	suffix := name[len(name)-SuffixLen:]
	for i := 0; i < len(suffix); i++ {
		if strings.IndexByte(SuffixAlphabet, suffix[i]) < 0 {
			return "", false
		}
	}
	return suffix, true
}
