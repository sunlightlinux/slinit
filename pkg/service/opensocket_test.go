package service

// openSocket is openSocketsAt for a service with no names to look up.
func (s *ProcessService) openSocket() error {
	return s.openSocketsAt(s.listenPaths(), s.SocketMulticastGroup())
}
