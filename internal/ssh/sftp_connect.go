package ssh

import (
	"github.com/pkg/sftp"
	"go.uber.org/zap"

	"github.com/ilaziness/vela/internal/usererr"
)

// TestSFTP verifies authentication and the SFTP subsystem on a temporary SSH
// connection. ctxKey selects the window's trust and keyboard-interactive prompts.
// It does not reuse or populate the manager's cached clients or logical sessions.
func (m *Manager) TestSFTP(hops []Endpoint, proxy ProxyConfig, ctxKey string) error {
	if len(hops) == 0 {
		return usererr.Coded("ssh.empty_hops", "Empty hop list")
	}
	target := hops[len(hops)-1]
	m.logger.Debug("Testing SFTP connection", zap.String("host", target.Host), zap.Int("port", target.Port))
	hc, err := m.dialHops(hops, m.dialTimeout(), proxy, ctxKey)
	if err != nil {
		return err
	}
	defer hc.Close()
	client, err := sftp.NewClient(hc.target)
	if err != nil {
		m.logger.Debug("SFTP subsystem test failed", zap.String("host", target.Host), zap.Error(err))
		return err
	}
	defer client.Close()
	if _, err := client.Getwd(); err != nil {
		m.logger.Debug("SFTP working directory test failed", zap.String("host", target.Host), zap.Error(err))
		return err
	}
	m.logger.Debug("Test SFTP connect successful", zap.String("host", target.Host), zap.Int("port", target.Port))
	return nil
}
