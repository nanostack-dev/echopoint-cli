package api

// CIProbe is a temporary change that measures CI; reverted before review.
func CIProbe(kind string) string {
	return "probe-" + kind
}
