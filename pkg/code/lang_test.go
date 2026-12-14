package code

import (
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestGlobalDefaultLang_ConcurrentRace(t *testing.T) {
	orig := GetGlobalDefaultLang()
	t.Cleanup(func() {
		_ = SetGlobalDefaultLang(orig)
	})

	sample := lang{en: "hello", zh_cn: "你好"}

	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		i := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 200; j++ {
				if (i+j)%3 == 0 {
					_ = SetGlobalDefaultLang("zh_cn")
				} else if (i+j)%3 == 1 {
					_ = SetGlobalDefaultLang("en")
				} else {
					_ = SetGlobalDefaultLang("invalid_lang")
				}
				gotLang := GetGlobalDefaultLang()
				assert.Contains(t, []string{"en", "zh_cn"}, gotLang)
				msg := sample.GetMessage()
				assert.Contains(t, []string{"hello", "你好"}, msg)
			}
		}()
	}
	wg.Wait()

	assert.NoError(t, SetGlobalDefaultLang("zh_cn"))
	assert.Equal(t, "zh_cn", GetGlobalDefaultLang())
	assert.Equal(t, "你好", sample.GetMessage())

	assert.Error(t, SetGlobalDefaultLang("fr"))
	assert.Equal(t, FALLBACK_LNG, GetGlobalDefaultLang())
	assert.Equal(t, "hello", sample.GetMessage())
}
