package workbench

import (
	"net/http"
	"path/filepath"

	"github.com/Lee-xeo/Claude-Cage/internal/appupdate"
	"github.com/Lee-xeo/Claude-Cage/internal/version"
)

func (s *Server) localUpdateProfileDir() string {
	if s.appUpdateConfigPath != "" {
		return filepath.Dir(s.appUpdateConfigPath)
	}
	return s.profile
}

func (s *Server) appAbout(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		jsonReply(w, version.CurrentBuild())
		return
	}
	path := s.appUpdateConfigPath
	if path == "" {
		path = s.configPath
	}
	jsonReply(w, appupdate.CheckAbout(r.Context(), path))
}

func (s *Server) appUpdateChannel(w http.ResponseWriter, r *http.Request) {
	profile := s.localUpdateProfileDir()
	if r.Method == http.MethodPost {
		var pref appupdate.ChannelPreference
		if !readJSON(w, r, &pref, 1024) {
			return
		}
		if !appupdate.ValidChannel(pref.Channel) {
			http.Error(w, "请选择有效的更新通道。", http.StatusBadRequest)
			return
		}
		if err := appupdate.SaveChannel(profile, pref.Channel); err != nil {
			http.Error(w, "无法保存更新通道，请重试。", http.StatusInternalServerError)
			return
		}
		jsonReply(w, pref)
		return
	}
	jsonReply(w, appupdate.ChannelPreference{Channel: appupdate.LoadChannel(profile)})
}
