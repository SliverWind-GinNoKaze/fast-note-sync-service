package api_router

import (
	"github.com/gin-gonic/gin"
	"github.com/haierkeys/fast-note-sync-service/internal/domain"
	pkgapp "github.com/haierkeys/fast-note-sync-service/pkg/app"
	"github.com/haierkeys/fast-note-sync-service/pkg/code"
	apperrors "github.com/haierkeys/fast-note-sync-service/pkg/errors"
	"strconv"
	"strings"
)

// Origins uses the same read permission as its parent resource. Never return
// unrestricted audit records or accept a client-supplied user or vault ID.
func (h *SyncLogHandler) Origins(kind domain.SyncLogType) gin.HandlerFunc {
	return func(c *gin.Context) {
		res := pkgapp.NewResponse(c)
		uid := pkgapp.GetUID(c)
		vault := c.Query("vault")
		hashes := strings.Split(c.Query("hashes"), ",")
		if uid <= 0 || vault == "" || len(hashes) > 96 {
			res.ToResponse(code.ErrorInvalidParams)
			return
		}
		for _, hash := range hashes {
			if _, err := strconv.ParseInt(hash, 10, 64); err != nil {
				res.ToResponse(code.ErrorInvalidParams)
				return
			}
		}
		ctx := c.Request.Context()
		vaultID, err := h.App.VaultService.MustGetID(ctx, uid, vault)
		if err != nil {
			apperrors.ErrorResponse(c, err)
			return
		}
		reader, ok := h.App.SyncLogRepo.(domain.SyncOriginReader)
		if !ok || vaultID <= 0 {
			res.ToResponse(code.ErrorInvalidParams)
			return
		}
		rows, err := reader.LatestOrigins(ctx, uid, vaultID, string(kind), hashes)
		if err != nil {
			res.ToResponse(code.ErrorDBQuery)
			return
		}
		_, name, _ := h.getClientInfo(c)
		c.Header("Cache-Control", "no-store")
		res.ToResponse(code.Success.WithData(gin.H{"clientName": name, "items": rows}))
	}
}
