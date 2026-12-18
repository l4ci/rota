package git

// IsObjectID reports whether s is a full SHA-1 or SHA-256 object ID, including
// the all-zero ID Git uses for absent objects.
func IsObjectID(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	for _, c := range s {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}
