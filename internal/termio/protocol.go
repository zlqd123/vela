package termio

// Protocol identifies a connection or local playback session. Empty/unknown is invalid.
type Protocol string

const (
	ProtocolSSH    Protocol = "ssh"
	ProtocolSFTP   Protocol = "sftp"
	ProtocolFTP    Protocol = "ftp"
	ProtocolWebDAV Protocol = "webdav"
	ProtocolSerial Protocol = "serial"
	// ProtocolReplay marks a local .gtr playback pane. It is not dialable
	// and must stay out of ParseProtocol.
	ProtocolReplay Protocol = "replay"
)

// IsFileProtocol reports sessions which display files without a terminal.
func IsFileProtocol(p Protocol) bool {
	return p == ProtocolSFTP || p == ProtocolFTP || p == ProtocolWebDAV
}

// ParseProtocol returns a known protocol or false.
func ParseProtocol(s string) (Protocol, bool) {
	switch Protocol(s) {
	case ProtocolSSH, ProtocolSFTP, ProtocolFTP, ProtocolWebDAV, ProtocolSerial:
		return Protocol(s), true
	default:
		return "", false
	}
}
