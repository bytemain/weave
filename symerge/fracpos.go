package symerge

// Sibling positions are strings compared bytewise. between always finds a
// string strictly between two others, so a block can be placed anywhere
// without renumbering its siblings.

const posDigits = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"

func digitIndex(c byte) int {
	switch {
	case c >= '0' && c <= '9':
		return int(c - '0')
	case c >= 'A' && c <= 'Z':
		return int(c-'A') + 10
	default:
		return int(c-'a') + 36
	}
}

// between returns a position p with a < p < b. An empty a means "before
// everything", an empty b "after everything". It requires a < b when both
// are set, and positions never end in the lowest digit, which keeps room
// below every position.
func between(a, b string) string {
	var out []byte
	for i := 0; ; i++ {
		lo := 0
		if i < len(a) {
			lo = digitIndex(a[i])
		}
		hi := len(posDigits)
		if b != "" && i < len(b) {
			hi = digitIndex(b[i])
		}
		if hi-lo > 1 {
			return string(append(out, posDigits[(lo+hi)/2]))
		}
		// No room at this digit: keep a's digit and look deeper. From here
		// on b no longer bounds us unless a and b still share the prefix.
		out = append(out, posDigits[lo])
		if hi != lo {
			b = ""
		}
	}
}
