package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"

	"dropzone/core/security"
)

type Settings struct {
	DeviceName        string                  `json:"device_name"`
	Visibility        security.VisibilityMode `json:"visibility"`
	DownloadDir       string                  `json:"download_dir"`
	AutoStart         bool                    `json:"auto_start"`
	AutoAcceptTrusted bool                    `json:"auto_accept_trusted"`
}

type SettingsStore struct {
	mu   sync.RWMutex
	path string
	data Settings
}

func LoadSettings(path string) (*SettingsStore, error) {
	host, _ := os.Hostname()
	if host == "" {
		host = "DropZone-Desktop"
	}
	def := Settings{
		DeviceName:        host,
		Visibility:        security.VisibilityEveryone,
		DownloadDir:       platformDefaultDownloadDir(),
		AutoStart:         platformIsAutoStartEnabled(),
		AutoAcceptTrusted: false, // Disabled by default per security model
	}

	ss := &SettingsStore{path: path, data: def}
	if path == "" {
		return ss, nil
	}
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return ss, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(raw, &ss.data); err != nil {
		return nil, err
	}
	if ss.data.DeviceName == "" {
		ss.data.DeviceName = def.DeviceName
	}
	if ss.data.Visibility == "" {
		ss.data.Visibility = security.VisibilityEveryone
	}
	if ss.data.DownloadDir == "" {
		ss.data.DownloadDir = def.DownloadDir
	}
	return ss, nil
}

func (s *SettingsStore) Get() Settings {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.data
}

func (s *SettingsStore) Update(next Settings) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.data = next
	if s.path == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(next, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}
