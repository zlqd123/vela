package sshui

// Payload holds the shared SSH/SFTP credentials in protocol.Draft.Payload.
type Payload struct {
	Host        string
	Port        int
	User        string
	Password    string
	KeyPath     string
	KeyPassword string
	CertPath    string
}

// DefaultPayload returns blank SSH/SFTP credentials with port 22.
func DefaultPayload() Payload {
	return Payload{Port: 22}
}
