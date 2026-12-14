package relay

// ioctlQueued asks a pipe how many bytes are in it (FIONREAD, which the
// syscall package does not name on macOS).
const ioctlQueued = 0x4004667f
