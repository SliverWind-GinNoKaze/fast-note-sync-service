package email

import (
	"github.com/stretchr/testify/assert"
	"testing"
)

func TestNewEmail(t *testing.T) {
	info := &SMTPInfo{
		Host:     "smtp.test.com",
		Port:     587,
		IsSSL:    true,
		UserName: "user",
		Password: "password",
		From:     "sender@test.com",
	}

	email := NewEmail(info)
	assert.NotNil(t, email)
	assert.Equal(t, "smtp.test.com", email.Host)
	assert.Equal(t, 587, email.Port)
	assert.True(t, email.IsSSL)
}

func TestEmail_DialerSSLAndTLSVerification(t *testing.T) {
	sslEmail := NewEmail(&SMTPInfo{
		Host:     "smtp.example.com",
		Port:     465,
		IsSSL:    true,
		UserName: "user",
		Password: "secret",
		From:     "sender@example.com",
	})
	d1 := sslEmail.newDialer()
	assert.True(t, d1.SSL)
	assert.NotNil(t, d1.TLSConfig)
	assert.False(t, d1.TLSConfig.InsecureSkipVerify, "TLS certificate verification must never be skipped")
	assert.Equal(t, "smtp.example.com", d1.TLSConfig.ServerName)

	plainEmail := NewEmail(&SMTPInfo{
		Host:  "smtp.example.com",
		Port:  587,
		IsSSL: false,
	})
	d2 := plainEmail.newDialer()
	assert.False(t, d2.SSL)
	assert.NotNil(t, d2.TLSConfig)
	assert.False(t, d2.TLSConfig.InsecureSkipVerify)
}
