package state

// SubagentSuffix returns the 6-character suffix ending a Subagent name.
// It reports false when the name does not end in six lowercase letters or digits.
func SubagentSuffix(name string) (string, bool) {
	if len(name) < 6 {
		return "", false
	}
	suffix := name[len(name)-6:]
	for i := 0; i < len(suffix); i++ {
		c := suffix[i]
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') {
			return "", false
		}
	}
	return suffix, true
}
