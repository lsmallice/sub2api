package nativeipv6

// PoolIdentity identifies the configured allocation and network interface. It
// does not allocate or probe a source address, and is immutable for a manager.
func (m *Manager) PoolIdentity() (prefix, networkInterface string) {
	if m == nil {
		return "", ""
	}
	return m.cfg.Prefix, m.cfg.Interface
}
