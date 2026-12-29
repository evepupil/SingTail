package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"github.com/singtail/singtail/internal/cfrelay"
	"github.com/singtail/singtail/internal/contract"
	"github.com/singtail/singtail/internal/engine"
)

const cfOptimizeTimeout = 45 * time.Second

func (s *Server) handleGetCFRelayPresets(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, cfrelay.BuiltInPresets())
}

func (s *Server) handleUpsertCFRelay(w http.ResponseWriter, r *http.Request) {
	var req contract.CFRelayNode
	if err := decodeJSON(r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	// Default new nodes to enabled unless explicitly editing an existing node.
	if strings.TrimSpace(req.ID) == "" && !req.Enabled {
		req.Enabled = true
	}

	prevNodes := s.cfRelays.List()
	saved, err := s.cfRelays.Upsert(req)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	// Pre-validate sing-box config generation with the updated CF relays.
	_, mode, activeExitID, _, _ := s.ctrl.State()
	if _, cfgErr := engine.GenerateSingBoxConfigWithOptions(
		s.tailnet.ListOrgs(),
		s.tailnet.ListExitNodes(),
		activeExitID,
		mode,
		s.rules.ListRules(),
		s.rules.ListProviders(),
		s.getSettings(),
		engine.ConfigOptions{
			RulesDir: filepath.Join(s.dataDir, "rules"),
			CFRelays: s.cfRelays.List(),
		},
	); cfgErr != nil {
		s.cfRelays = cfrelay.NewManager(prevNodes)
		writeJSONError(w, http.StatusBadRequest, cfgErr.Error())
		return
	}

	s.ensureActiveExitSelected()
	if err := s.reloadRuntimeIfRunning(r.Context()); err != nil {
		s.cfRelays = cfrelay.NewManager(prevNodes)
		_ = s.reloadRuntimeIfRunning(context.Background())
		writeJSONError(w, http.StatusInternalServerError, fmt.Sprintf("应用 CF 中转配置失败，已回滚: %v", err))
		return
	}

	if err := s.saveState(); err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	_ = saved
	s.writeSnapshot(w, contract.PeriodLive)
}

func (s *Server) handleDeleteCFRelay(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.URL.Query().Get("id"))
	if id == "" {
		writeJSONError(w, http.StatusBadRequest, "缺少 CF 中转节点 id 参数")
		return
	}

	_, _, activeExitID, _, _ := s.ctrl.State()
	if err := s.cfRelays.Delete(id); err != nil {
		if errors.Is(err, cfrelay.ErrNotFound) {
			writeJSONError(w, http.StatusNotFound, err.Error())
			return
		}
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	remaining := s.allExitNodes()
	if activeExitID == id || activeExitID == "" {
		nextID := resolveInitialExitID("", remaining)
		s.ctrl.SetActiveExitID(nextID)
		if nextID == "" {
			s.ctrl.SetTun(false)
			s.ctrl.SetConnections(nil)
			s.cleanupServiceSystemProxy(s.getSettings().MixedPort)
		}
	} else if len(remaining) == 0 {
		s.ctrl.SetTun(false)
		s.ctrl.SetConnections(nil)
		s.cleanupServiceSystemProxy(s.getSettings().MixedPort)
	}

	if s.shouldManageSingBox() {
		tunEnabled, _, _, _, _ := s.ctrl.State()
		if tunEnabled || (s.rt != nil && s.rt.IsRunning()) {
			if err := s.applySingBoxRuntime(r.Context()); err != nil {
				writeJSONError(w, http.StatusInternalServerError, err.Error())
				return
			}
		}
	}

	if err := s.saveState(); err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.writeSnapshot(w, contract.PeriodLive)
}

func (s *Server) handleImportCFRelays(w http.ResponseWriter, r *http.Request) {
	var req contract.ImportCFRelaysRequest
	if err := decodeJSON(r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	parsed, err := cfrelay.ParseImportText(req.RawText)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	imported, err := s.cfRelays.ImportMany(parsed)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	s.ensureActiveExitSelected()
	if err := s.reloadRuntimeIfRunning(r.Context()); err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if err := s.saveState(); err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}

	snap, err := s.buildSnapshot(contract.PeriodLive)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, contract.ImportCFRelaysResponse{
		Imported: len(imported),
		Nodes:    imported,
		Snapshot: snap,
	})
}

func (s *Server) handleExportCFRelays(w http.ResponseWriter, r *http.Request) {
	var req contract.ExportCFRelaysRequest
	if err := decodeJSON(r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	var targets []contract.CFRelayNode
	if id := strings.TrimSpace(req.NodeID); id != "" {
		node, ok := s.cfRelays.Get(id)
		if !ok {
			writeJSONError(w, http.StatusNotFound, cfrelay.ErrNotFound.Error())
			return
		}
		targets = []contract.CFRelayNode{node}
	} else {
		targets = s.cfRelays.List()
	}

	resp, err := cfrelay.ExportNodes(targets, req.Format, req.Variant, s.getSettings().ExitTransport)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleOptimizeCFRelays(w http.ResponseWriter, r *http.Request) {
	var req contract.CFOptimizeRequest
	if err := decodeJSON(r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	// Fill target SNI and port from node when nodeId is provided.
	if nodeID := strings.TrimSpace(req.NodeID); nodeID != "" {
		if node, ok := s.cfRelays.Get(nodeID); ok {
			if strings.TrimSpace(req.ServerName) == "" {
				req.ServerName = node.ServerName
			}
			if req.Port <= 0 {
				req.Port = node.Port
			}
		}
	}

	settings := s.getSettings()
	tunEnabled, mode, _, _, _ := s.ctrl.State()
	tunWarn := ""
	if tunEnabled && settings.ProxyMode != contract.ProxyModeMixed && mode != contract.ModeDirect {
		tunWarn = "当前正运行 TUN 虚拟网卡，测速可能经过当前代理出口；建议切到混合代理或暂停 TUN 后再测以获得最准本机直连优选结果"
	}

	optCtx, cancel := context.WithTimeout(r.Context(), cfOptimizeTimeout)
	defer cancel()

	res, err := s.cfOptimizer.Optimize(optCtx, req, tunWarn)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	if strings.TrimSpace(req.SourceMode) == "online" && strings.TrimSpace(req.SourceURL) != "" {
		s.mu.Lock()
		s.settings.CFOptimizeSourceURL = strings.TrimSpace(req.SourceURL)
		s.mu.Unlock()
		_ = s.saveState()
	}

	if req.ApplyBest && strings.TrimSpace(req.NodeID) != "" && (res.BestIPv4 != nil || res.BestIPv6 != nil) {
		if _, applyErr := s.cfRelays.ApplyOptimizedResult(
			req.NodeID,
			res.BestIPv4,
			res.BestIPv6,
			res.SourceSummary,
			time.Now(),
		); applyErr == nil {
			res.AppliedNodeID = strings.TrimSpace(req.NodeID)
			if reloadErr := s.reloadRuntimeIfRunning(r.Context()); reloadErr != nil {
				writeJSONError(w, http.StatusInternalServerError, fmt.Sprintf("优选结果已保存但重载内核失败: %v", reloadErr))
				return
			}
			_ = s.saveState()
			if snap, snapErr := s.buildSnapshot(contract.PeriodLive); snapErr == nil {
				res.Snapshot = &snap
			}
		}
	}

	writeJSON(w, http.StatusOK, res)
}
