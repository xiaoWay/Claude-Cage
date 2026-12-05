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

func (s *Server) localUpdateConfigPath() string {
	if s.appUpdateConfigPath != "" {
		return s.appUpdateConfigPath
	}
	return s.configPath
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

func (s *Server) sourceUpdateManager() *appupdate.SourceUpdater {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sourceUpdater == nil {
		s.sourceUpdater = appupdate.NewSourceUpdater()
	}
	return s.sourceUpdater
}

func (s *Server) appSourceUpdate(w http.ResponseWriter, r *http.Request) {
	mgr := s.sourceUpdateManager()
	if r.Method == http.MethodPost {
		if s.localRollbackManager().Active() {
			http.Error(w, "已有版本回滚任务正在进行，请等待完成或取消后再执行源码升级。", http.StatusConflict)
			return
		}
		status, err := mgr.Start(s.localUpdateConfigPath())
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		jsonReply(w, status)
		return
	}
	jsonReply(w, mgr.Status())
}

func (s *Server) appSourceUpdateCancel(w http.ResponseWriter, r *http.Request) {
	jsonReply(w, s.sourceUpdateManager().Cancel())
}

func (s *Server) appSourceUpdateApply(w http.ResponseWriter, r *http.Request) {
	status, err := s.sourceUpdateManager().Apply()
	if err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	jsonReply(w, status)
}

func (s *Server) localRollbackManager() *appupdate.RollbackManager {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.rollbackManager == nil {
		s.rollbackManager = appupdate.NewRollbackManager()
	}
	return s.rollbackManager
}

func (s *Server) appRollbackTargets(w http.ResponseWriter, r *http.Request) {
	if appupdate.LoadChannel(s.localUpdateProfileDir()) != appupdate.ChannelBeta {
		http.Error(w, "请先开启 Beta 内测更新通道，再使用版本回滚功能。", http.StatusBadRequest)
		return
	}
	jsonReply(w, appupdate.ListRollbackTargets(r.Context(), s.localUpdateConfigPath()))
}

func (s *Server) appRollback(w http.ResponseWriter, r *http.Request) {
	mgr := s.localRollbackManager()
	if r.Method == http.MethodPost {
		if s.sourceUpdateManager().Active() {
			http.Error(w, "已有源码升级任务正在进行，请等待完成或取消后再执行回滚。", http.StatusConflict)
			return
		}
		var req appupdate.RollbackRequest
		if !readJSON(w, r, &req, 4096) {
			return
		}
		status, err := mgr.Start(s.localUpdateConfigPath(), req)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		jsonReply(w, status)
		return
	}
	jsonReply(w, mgr.Status())
}

func (s *Server) appRollbackCancel(w http.ResponseWriter, r *http.Request) {
	jsonReply(w, s.localRollbackManager().Cancel())
}

func (s *Server) appRollbackApply(w http.ResponseWriter, r *http.Request) {
	status, err := s.localRollbackManager().Apply()
	if err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	jsonReply(w, status)
}
