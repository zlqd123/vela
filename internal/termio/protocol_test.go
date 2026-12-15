package termio

import "testing"

func TestParseProtocol(t *testing.T) {
	for _, test := range []struct {
		input string
		want  Protocol
		valid bool
	}{
		{"ssh", ProtocolSSH, true},
		{"sftp", ProtocolSFTP, true},
		{"serial", ProtocolSerial, true},
		{"replay", "", false},
		{"", "", false},
		{"SFTP", "", false},
		{" sftp", "", false},
		{"ftp", ProtocolFTP, true},
		{"webdav", ProtocolWebDAV, true},
		{"http", "", false},
	} {
		t.Run(test.input, func(t *testing.T) {
			got, valid := ParseProtocol(test.input)
			if got != test.want || valid != test.valid {
				t.Fatalf("ParseProtocol(%q) = %q, %v; want %q, %v", test.input, got, valid, test.want, test.valid)
			}
		})
	}
}
