package targets

// BuildCount is the number of directories b has built.
func BuildCount(b *Builds) int { return len(b.errs) }
