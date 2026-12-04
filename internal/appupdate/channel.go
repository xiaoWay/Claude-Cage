package appupdate

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"

	"github.com/Lee-xeo/Claude-Cage/internal/appupdate/catalog"
	"github.com/Lee-xeo/Claude-Cage/internal/host"
)

const (
	ChannelStable         = catalog.ChannelStable
	ChannelBeta           = catalog.ChannelBeta
	ChannelPreferenceFile = "update-channel.json"
)

// ChannelPreference is stored beside config.json (never inside it) so older
// Cage versions with DisallowUnknownFields on config.json remain compatible.
type ChannelPreference struct {
	Channel string `json:"channel"`
}

func ValidChannel(channel string) bool {
	return catalog.ValidChannel(channel)
}

func LoadChannel(profileDir string) string {
	if profileDir == "" {
		return ChannelStable
	}
	path := filepath.Join(profileDir, ChannelPreferenceFile)
	st, err := os.Lstat(path)
	if err != nil || !st.Mode().IsRegular() || st.Size() > 4096 {
		return ChannelStable
	}
	f, err := os.Open(path)
	if err != nil {
		return ChannelStable
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, 4096))
	if err != nil {
		return ChannelStable
	}
	var pref ChannelPreference
	if json.Unmarshal(data, &pref) != nil || !ValidChannel(pref.Channel) {
		return ChannelStable
	}
	return pref.Channel
}

func SaveChannel(profileDir, channel string) error {
	if !ValidChannel(channel) {
		return errors.New("请选择有效的更新通道。")
	}
	if profileDir == "" {
		return errors.New("无法确定更新配置目录。")
	}
	if err := host.EnsurePrivateDir(profileDir); err != nil {
		return err
	}
	path := filepath.Join(profileDir, ChannelPreferenceFile)
	if st, err := os.Lstat(path); err == nil && st.Mode()&os.ModeSymlink != 0 {
		return errors.New("更新通道配置文件不能是符号链接。")
	}
	data, err := json.MarshalIndent(ChannelPreference{Channel: channel}, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	tmp, err := os.CreateTemp(profileDir, ".update-channel-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err = tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err = tmp.Close(); err != nil {
		return err
	}
	if err = host.ProtectFile(tmpPath); err != nil {
		return err
	}
	if err = os.Rename(tmpPath, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}
