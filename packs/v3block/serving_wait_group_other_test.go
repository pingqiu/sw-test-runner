//go:build !unix

package v3block

// liveGroupMembers: the serving-wait tests that read process groups run only
// with a POSIX bash and /proc (they skip elsewhere).
func liveGroupMembers(int) []int { return nil }
