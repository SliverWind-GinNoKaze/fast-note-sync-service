package json

import (
	"bytes"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
)

func TestJSON_MarshalUnmarshal(t *testing.T) {
	data := map[string]interface{}{
		"key": "value",
		"num": float64(123),
	}

	// Test Marshal
	bytesData, err := Marshal(data)
	assert.NoError(t, err)
	assert.NotEmpty(t, bytesData)

	// Test Unmarshal
	var unmarshaled map[string]interface{}
	err = Unmarshal(bytesData, &unmarshaled)
	assert.NoError(t, err)
	assert.Equal(t, data, unmarshaled)
}

func TestJSON_ConfigDefault(t *testing.T) {
	data := map[string]interface{}{
		"hello": "world",
	}

	// Test Encoder
	var buf bytes.Buffer
	encoder := ConfigDefault.NewEncoder(&buf)
	err := encoder.Encode(data)
	assert.NoError(t, err)

	encodedStr := buf.String()
	assert.Contains(t, encodedStr, `"hello"`)
	assert.Contains(t, encodedStr, `"world"`)

	// Test Decoder
	var output map[string]interface{}
	decoder := ConfigDefault.NewDecoder(&buf)
	err = decoder.Decode(&output)
	assert.NoError(t, err)
	assert.Equal(t, "world", output["hello"])
}

func TestJSON_MarshalInvalidUTF8ProducesValidUTF8(t *testing.T) {
	type payload struct {
		Path    string `json:"path"`
		Content string `json:"content"`
	}

	rawInvalid := string([]byte{'a', 0xff, 0xfe, 'b', 0xc3, 0x28, 'c'})
	assert.False(t, utf8.ValidString(rawInvalid), "test input must contain invalid UTF-8 bytes")

	in := payload{
		Path:    "notes/" + rawInvalid + ".md",
		Content: "hello " + rawInvalid + " world",
	}

	out, err := Marshal(in)
	assert.NoError(t, err)
	assert.True(t, utf8.Valid(out), "Marshal output must always be valid UTF-8 to avoid WebSocket gws invalid text encoding disconnects")

	var decoded payload
	err = Unmarshal(out, &decoded)
	assert.NoError(t, err)
	assert.True(t, utf8.ValidString(decoded.Path))
	assert.True(t, utf8.ValidString(decoded.Content))
	assert.Contains(t, decoded.Content, "\uFFFD")
}
