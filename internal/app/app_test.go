package app

import (
	"sync"
	"testing"
	"time"

	pkgapp "github.com/haierkeys/fast-note-sync-service/pkg/app"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

func TestApp_GetSupportRecordsReturnsIsolatedCopy(t *testing.T) {
	a := &App{
		Infra: &Infra{
			logger: zap.NewNop(),
		},
	}
	a.UpdateSupportRecords("en", []pkgapp.SupportRecord{
		{Name: "Alice", Amount: "10", Unit: "CNY", Time: time.Now().Format("2006/01/02 15:04:05")},
	})

	// Mutating the returned map and slice must not affect internal state
	snapshot := a.GetSupportRecords()
	snapshot["en"][0].Name = "Tampered"
	snapshot["evil"] = []pkgapp.SupportRecord{{Name: "Mallory"}}

	fresh := a.GetSupportRecords()
	require.Equal(t, "Alice", fresh["en"][0].Name)
	_, hasEvil := fresh["evil"]
	require.False(t, hasEvil)

	// Concurrent reads and writes must be race-free
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				m := a.GetSupportRecords()
				for k, v := range m {
					_ = k
					_ = len(v)
				}
			}
		}()
	}
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				a.UpdateSupportRecords("en", []pkgapp.SupportRecord{
					{Name: "Bob", Amount: "20", Unit: "CNY", Time: time.Now().Format("2006/01/02 15:04:05")},
				})
			}
		}()
	}
	wg.Wait()
}

func TestApp_GetSupportRecordsPage_Amount6MWindow(t *testing.T) {
	a := &App{
		Infra: &Infra{
			logger: zap.NewNop(),
		},
	}
	now := time.Now()
	recent2m := now.AddDate(0, -2, 0).Format("2006/01/02 15:04:05")
	within6m := now.AddDate(0, -4, -15).Format("2006/01/02 15:04:05")
	older7m := now.AddDate(0, -7, 0).Format("2006/01/02 15:04:05")

	a.UpdateSupportRecords("en", []pkgapp.SupportRecord{
		{Name: "Recent2M", Amount: "10", Unit: "CNY", Time: recent2m},
		{Name: "Within6M", Amount: "50", Unit: "CNY", Time: within6m},
		{Name: "Older7M", Amount: "100", Unit: "CNY", Time: older7m},
	})

	recs3m, total3m := a.GetSupportRecordsPage("en", "amount_3m", "desc", 1, 10)
	require.Equal(t, 1, total3m)
	require.Len(t, recs3m, 1)
	require.Equal(t, "Recent2M", recs3m[0].Name)

	recs6m, total6m := a.GetSupportRecordsPage("en", "amount_6m", "desc", 1, 10)
	require.Equal(t, 2, total6m)
	require.Len(t, recs6m, 2)
	require.Equal(t, "Within6M", recs6m[0].Name)
	require.Equal(t, "Recent2M", recs6m[1].Name)
}

func TestApp_ConcurrentSetAndGetWSS(t *testing.T) {
	a := &App{
		Infra: &Infra{
			config: &AppConfig{},
			logger: zap.NewNop(),
		},
	}

	wss1 := pkgapp.NewWebsocketServer(pkgapp.WSConfig{}, a)
	wss2 := pkgapp.NewWebsocketServer(pkgapp.WSConfig{}, a)

	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				if (id+j)%2 == 0 {
					a.SetWSS(wss1)
				} else {
					a.SetWSS(wss2)
				}
			}
		}(i)
	}
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				_ = a.GetWSS()
				a.BroadcastClientInfo()
			}
		}()
	}
	wg.Wait()
	require.NotNil(t, a.GetWSS())
}
