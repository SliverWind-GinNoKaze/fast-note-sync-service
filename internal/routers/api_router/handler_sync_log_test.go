package api_router

import (
	"testing"

	"github.com/haierkeys/fast-note-sync-service/internal/app"
	"github.com/haierkeys/fast-note-sync-service/pkg/code"
	"github.com/stretchr/testify/assert"
)

func TestSyncLogHandler_ListRestrictedTokenRequiresVault(t *testing.T) {
	testApp := app.NewTestApp(&app.Services{})
	handler := NewSyncLogHandler(testApp)
	c, w := newAdminTestContext("GET", "/api/sync-logs", "", 1)
	c.Set("vaults", "VaultA")

	handler.List(c)

	assert.Equal(t, 200, w.Code)
	assertResponseCode(t, w, code.ErrorAuthTokenScopeRestricted.Code())
}
