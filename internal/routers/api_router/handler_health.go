// Package api_router provides HTTP API router handlers
// Package api_router 提供 HTTP API 路由处理器
package api_router

import (
	"time"

	"github.com/haierkeys/fast-note-sync-service/internal/app"
	"github.com/haierkeys/fast-note-sync-service/internal/dto"
	pkgapp "github.com/haierkeys/fast-note-sync-service/pkg/app"
	"github.com/haierkeys/fast-note-sync-service/pkg/code"

	"github.com/gin-gonic/gin"
)

// HealthHandler health check handler
// HealthHandler 健康检查处理器
type HealthHandler struct {
	*Handler
}

// NewHealthHandler creates health check handler instance
// NewHealthHandler 创建健康检查处理器实例
func NewHealthHandler(a *app.App) *HealthHandler {
	return &HealthHandler{Handler: NewHandler(a)}
}

// HealthResponse health check response
// HealthResponse 健康检查响应
type HealthResponse struct {
	ResourceHints resourceHints           `json:"resourceHints"`
	Status        string                  `json:"status"`              // "healthy" or "unhealthy" // "healthy" 或 "unhealthy"
	Version       string                  `json:"version"`             // Service version number // 服务版本号
	Uptime        float64                 `json:"uptime"`              // Uptime (seconds) // 运行时间（秒）
	Database      string                  `json:"database"`            // "connected" or "error" // "connected" 或 "error"
	Integrity     *dto.HealthIntegrityDTO `json:"integrity,omitempty"` // Data consistency risk state // 数据一致性风险状态
}

// Check health check interface
// @Summary Health check
// @Description Check service health status, including database connection
// @Tags System
// @Produce json
// @Success 200 {object} HealthResponse
// @Router /api/health [get]
func (h *HealthHandler) Check(c *gin.Context) {
	hints := currentResourceHints()
	if h.App != nil {
		hints = resourceHintsFromSnapshot(h.App.EvaluateLoadSnapshot())
	}
	response := HealthResponse{
		ResourceHints: hints,
		Status:        "healthy",
		Version:       h.App.Version().Version,
		Uptime:        time.Since(h.App.StartTime).Seconds(),
		Database:      "connected",
	}

	if h.App != nil && h.App.Services != nil && h.App.HealthService != nil {
		response.Integrity = h.App.HealthService.Snapshot()
	}

	// Check database connection
	// 检查数据库连接
	if err := h.App.DB.Raw("SELECT 1").Error; err != nil {
		response.Status = "unhealthy"
		response.Database = "error"
		if h.App.Services != nil && h.App.HealthService != nil {
			h.App.HealthService.RecordRiskEvent(
				"database_error",
				"error",
				"Database health check failed",
				map[string]string{"error": err.Error()},
			)
		}
		pkgapp.NewResponse(c).ToResponse(code.Failed.WithData(response))
		return
	}

	pkgapp.NewResponse(c).ToResponse(code.Success.WithData(response))
}
