//go:build !linux && !darwin

package relay

// ioctlQueued: 0 where a pipe is not asked how many bytes are in it.
const ioctlQueued = 0
