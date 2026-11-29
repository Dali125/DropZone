//go:build !windows && !linux

package discovery

import (
	"context"
	"fmt"
)

type StubBLEService struct {
	cfg   BLEConfig
	onLog func(string)
}

func NewBLEService(cfg BLEConfig, _ *Registry, onLog func(string)) *StubBLEService {
	return &StubBLEService{cfg: cfg, onLog: onLog}
}

func (s *StubBLEService) Run(ctx context.Context) error {
	if s.onLog != nil {
		s.onLog(fmt.Sprintf("ble: BlueZ D-Bus adapter pending on non-Windows host; continuing with mDNS discovery"))
	}
	<-ctx.Done()
	return nil
}
