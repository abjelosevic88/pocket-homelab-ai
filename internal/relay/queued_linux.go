package relay

import "syscall"

// ioctlQueued asks a pipe how many bytes are in it.
const ioctlQueued = syscall.TIOCINQ
