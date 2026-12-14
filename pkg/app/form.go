package app

import (
	"bytes"
	stdjson "encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	ut "github.com/go-playground/universal-translator"
	"github.com/go-playground/validator/v10"
	"github.com/haierkeys/fast-note-sync-service/pkg/json"
)

const (
	// maxRequestParamBodyBytes caps the JSON body bytes read by RequestParam to prevent OOM.
	maxRequestParamBodyBytes = 2 << 20 // 2 MiB
	// paramConflictSentinel is returned when request sources contain conflicting values (e.g. "vault" and "Vault")
	// so downstream security checks (like VerifyVaultAccess) fail closed instead of allowing a case-bypass.
	paramConflictSentinel = "\x00conflict"
)

type readCloserWrapper struct {
	io.Reader
	io.Closer
}

type ValidError struct {
	Key     string
	Message string
}

type ValidErrors []*ValidError

func (v *ValidError) Error() string {
	return v.Message
}

func (v *ValidError) Field() string {
	return v.Key
}

func (v *ValidError) Map() map[string]string {
	return map[string]string{v.Key: v.Message}
}

func (v ValidErrors) Error() string {
	return strings.Join(v.Errors(), ",")
}

func (v ValidErrors) Errors() []string {
	var errs []string
	for _, err := range v {
		errs = append(errs, err.Error())
	}

	return errs
}

func (v ValidErrors) ErrorsToString() string {
	var errs []string
	for _, err := range v {
		errs = append(errs, err.Error())
	}

	return strings.Join(errs, ",")
}

func (v ValidErrors) Maps() []map[string]string {
	var maps []map[string]string
	for _, err := range v {
		maps = append(maps, err.Map())
	}

	return maps
}

func (v ValidErrors) MapsToString() string {
	maps := v.Maps()
	re, _ := json.Marshal(maps)
	return string(re)
}

// BindAndValid bind request parameters and perform validation, supporting multiple languages
// BindAndValid 绑定请求参数并进行验证，支持多语言
func BindAndValid(c *gin.Context, obj interface{}) (bool, ValidErrors) {
	var errs ValidErrors

	// Reject non-empty bodies with unsupported Content-Type (e.g. text/plain or missing)
	// before Gin falls back to binding.Form and silently discards the body (PR #496).
	if c.Request != nil && c.Request.Body != nil && c.Request.Body != http.NoBody {
		contentType := strings.ToLower(strings.TrimSpace(c.ContentType()))
		supported := contentType == "application/json" ||
			contentType == "application/x-www-form-urlencoded" ||
			contentType == "multipart/form-data"
		if !supported {
			hasBody := c.Request.ContentLength > 0
			if !hasBody && c.Request.ContentLength < 0 {
				var peek [1]byte
				n, readErr := c.Request.Body.Read(peek[:])
				if n > 0 {
					hasBody = true
					origBody := c.Request.Body
					c.Request.Body = &readCloserWrapper{
						Reader: io.MultiReader(bytes.NewReader(peek[:n]), origBody),
						Closer: origBody,
					}
				} else if readErr != nil && readErr != io.EOF {
					hasBody = true
				}
			}
			if hasBody {
				errs = append(errs, &ValidError{
					Key:     "Content-Type",
					Message: fmt.Sprintf("unsupported Content-Type %q for non-empty request body; expected application/json, application/x-www-form-urlencoded, or multipart/form-data", contentType),
				})
				return false, errs
			}
		}
	}

	// Use global validator for validation
	// 使用全局验证器进行验证
	if err := c.ShouldBind(obj); err != nil {
		// If verification fails, check error type
		// 如果验证失败，检查错误类型
		if validationErrors, ok := err.(validator.ValidationErrors); ok {
			// Safely extract translator; fall back to raw validation error if absent
			// 安全断言翻译器；缺失时回退原始校验错误避免 panic
			trans, hasTrans := c.Value("trans").(ut.Translator)

			// Iterate through validation errors and translate them
			// 遍历验证错误并进行翻译
			for _, validationErr := range validationErrors {
				msg := validationErr.Error()
				if hasTrans && trans != nil {
					msg = validationErr.Translate(trans)
				}
				errs = append(errs, &ValidError{
					Key:     validationErr.Field(),
					Message: msg,
				})
			}
		} else {
			errs = append(errs, &ValidError{
				Key:     "body",
				Message: err.Error(),
			})
		}

		return false, errs // Return validation error // 返回验证错误
	}

	return true, nil // Binding and validation both succeeded, returns true // 绑定和验证都成功，返回 true
}

func formatParamValue(val interface{}) string {
	if val == nil {
		return ""
	}
	if strVal, ok := val.(string); ok {
		return strVal
	}
	switch valType := val.(type) {
	case float64:
		return strconv.FormatFloat(valType, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(valType)
	default:
		return fmt.Sprintf("%v", val)
	}
}

// RequestParam extracts the specified parameter from the request without consuming or breaking the request body stream.
// RequestParam 从请求中提取指定参数（支持 Query、Form、JSON Body），且不消费或破坏请求体流。
func RequestParam(c *gin.Context, key string) string {
	if c.Request == nil {
		return ""
	}
	var result string
	merge := func(value string) {
		if value == "" {
			return
		}
		if result != "" && result != value {
			result = paramConflictSentinel
			return
		}
		result = value
	}
	for _, v := range c.QueryArray(key) {
		merge(v)
	}
	switch strings.ToLower(c.ContentType()) {
	case "application/x-www-form-urlencoded", "multipart/form-data":
		for _, v := range c.PostFormArray(key) {
			merge(v)
		}
	case "application/json":
		body := c.Request.Body
		if body == nil || body == http.NoBody {
			return result
		}
		b, err := io.ReadAll(io.LimitReader(body, maxRequestParamBodyBytes+1))
		c.Request.Body = &readCloserWrapper{Reader: io.MultiReader(bytes.NewReader(b), body), Closer: body}
		if err != nil || len(b) > maxRequestParamBodyBytes {
			return paramConflictSentinel
		}
		// Read keys in order. A map collapses duplicate keys before we can compare them.
		dec := stdjson.NewDecoder(bytes.NewReader(b))
		if start, err := dec.Token(); err != nil || start != stdjson.Delim('{') {
			return result
		}
		for dec.More() {
			k, err := dec.Token()
			if err != nil {
				return paramConflictSentinel
			}
			var val any
			if err := dec.Decode(&val); err != nil {
				return paramConflictSentinel
			}
			if name, ok := k.(string); ok && strings.EqualFold(name, key) {
				merge(formatParamValue(val))
			}
		}
	}
	return result
}
