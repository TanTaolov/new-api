package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	taskdto "github.com/QuantumNous/new-api/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestResetStatusCode(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name             string
		statusCode       int
		statusCodeConfig string
		expectedCode     int
	}{
		{
			name:             "map string value",
			statusCode:       429,
			statusCodeConfig: `{"429":"503"}`,
			expectedCode:     503,
		},
		{
			name:             "map int value",
			statusCode:       429,
			statusCodeConfig: `{"429":503}`,
			expectedCode:     503,
		},
		{
			name:             "skip invalid string value",
			statusCode:       429,
			statusCodeConfig: `{"429":"bad-code"}`,
			expectedCode:     429,
		},
		{
			name:             "skip status code 200",
			statusCode:       200,
			statusCodeConfig: `{"200":503}`,
			expectedCode:     200,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			newAPIError := &types.NewAPIError{
				StatusCode: tc.statusCode,
			}
			ResetStatusCode(newAPIError, tc.statusCodeConfig)
			require.Equal(t, tc.expectedCode, newAPIError.StatusCode)
		})
	}
}

func TestRelayErrorHandlerTruncatesInvalidJSONBodyInLog(t *testing.T) {
	withDebugEnabled(t, false)

	body := strings.Repeat("b", common.LocalLogContentLimit+256)
	var logBuffer bytes.Buffer

	common.LogWriterMu.Lock()
	oldWriter := gin.DefaultErrorWriter
	gin.DefaultErrorWriter = &logBuffer
	common.LogWriterMu.Unlock()
	t.Cleanup(func() {
		common.LogWriterMu.Lock()
		gin.DefaultErrorWriter = oldWriter
		common.LogWriterMu.Unlock()
	})

	resp := &http.Response{
		StatusCode: http.StatusInternalServerError,
		Body:       io.NopCloser(strings.NewReader(body)),
	}

	newAPIError := RelayErrorHandler(context.Background(), resp, false)

	require.NotNil(t, newAPIError)
	require.Equal(t, "bad response status code 500", newAPIError.Error())
	require.Contains(t, logBuffer.String(), "[truncated")
	require.Contains(t, logBuffer.String(), fmt.Sprintf("original_length=%d", len(body)))
	require.NotContains(t, logBuffer.String(), strings.Repeat("b", common.LocalLogContentLimit+1))
}

func TestRelayErrorHandlerKeepsStructuredErrorMessage(t *testing.T) {
	message := strings.Repeat("c", common.LocalLogContentLimit+256)
	body := `{"message":"` + message + `"}`
	resp := &http.Response{
		StatusCode: http.StatusInternalServerError,
		Body:       io.NopCloser(strings.NewReader(body)),
	}

	newAPIError := RelayErrorHandler(context.Background(), resp, false)

	require.NotNil(t, newAPIError)
	require.Equal(t, message, newAPIError.Error())
}

func TestRelayErrorHandlerKeepsOpenAIErrorMessage(t *testing.T) {
	message := strings.Repeat("d", common.LocalLogContentLimit+256)
	body := `{"error":{"message":"` + message + `","type":"server_error","code":"server_error"}}`
	resp := &http.Response{
		StatusCode: http.StatusInternalServerError,
		Body:       io.NopCloser(strings.NewReader(body)),
	}

	newAPIError := RelayErrorHandler(context.Background(), resp, false)

	require.NotNil(t, newAPIError)
	require.Equal(t, message, newAPIError.Error())
}

func TestRelayErrorHandlerKeepsInvalidJSONBodyInDebugLog(t *testing.T) {
	withDebugEnabled(t, true)

	body := strings.Repeat("e", common.LocalLogContentLimit+256)
	var logBuffer bytes.Buffer

	common.LogWriterMu.Lock()
	oldWriter := gin.DefaultErrorWriter
	gin.DefaultErrorWriter = &logBuffer
	common.LogWriterMu.Unlock()
	t.Cleanup(func() {
		common.LogWriterMu.Lock()
		gin.DefaultErrorWriter = oldWriter
		common.LogWriterMu.Unlock()
	})

	resp := &http.Response{
		StatusCode: http.StatusInternalServerError,
		Body:       io.NopCloser(strings.NewReader(body)),
	}

	newAPIError := RelayErrorHandler(context.Background(), resp, false)

	require.NotNil(t, newAPIError)
	require.NotContains(t, logBuffer.String(), "[truncated")
	require.Contains(t, logBuffer.String(), body)
}

func TestRelayErrorHandlerRewritesUpstreamQuotaInsufficient(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name       string
		statusCode int
		body       string
		wantMsg    string
		wantLog    string
	}{
		{
			name:       "403 openai error payload",
			statusCode: http.StatusForbidden,
			body:       `{"error":{"message":"用户额度不足, 剩余额度: $0.10 (request id: req-1)","type":"new_api_error","code":"insufficient_user_quota"}}`,
			wantMsg:    UpstreamInsufficientQuotaMessage,
			wantLog:    "status_code=403, " + UpstreamInsufficientQuotaMessage,
		},
		{
			name:       "403 general message payload",
			statusCode: http.StatusForbidden,
			body:       `{"message":"用户额度不足, 剩余额度: $0.00"}`,
			wantMsg:    UpstreamInsufficientQuotaMessage,
			wantLog:    "status_code=403, " + UpstreamInsufficientQuotaMessage,
		},
		{
			name:       "403 plain text payload",
			statusCode: http.StatusForbidden,
			body:       "status_code=403, 用户额度不足, 剩余额度: $0.00",
			wantMsg:    UpstreamInsufficientQuotaMessage,
			wantLog:    "status_code=403, " + UpstreamInsufficientQuotaMessage,
		},
		{
			name:       "wrapped status_code=403 in 500 payload",
			statusCode: http.StatusInternalServerError,
			body:       `{"error":{"message":"status_code=403, 用户额度不足, 剩余额度: $0.00","type":"upstream_error"}}`,
			wantMsg:    UpstreamInsufficientQuotaMessage,
			wantLog:    "status_code=500, " + UpstreamInsufficientQuotaMessage,
		},
		{
			name:       "403 unrelated error remains unchanged",
			statusCode: http.StatusForbidden,
			body:       `{"error":{"message":"Permission denied","type":"upstream_error"}}`,
			wantMsg:    "Permission denied",
			wantLog:    "status_code=403, Permission denied",
		},
		{
			name:       "400 without status_code=403 remains unchanged",
			statusCode: http.StatusBadRequest,
			body:       `{"error":{"message":"用户额度不足, 剩余额度: $0.00","type":"upstream_error"}}`,
			wantMsg:    "用户额度不足, 剩余额度: $0.00",
			wantLog:    "status_code=400, 用户额度不足, 剩余额度: $0.00",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			resp := &http.Response{
				StatusCode: tc.statusCode,
				Body:       io.NopCloser(strings.NewReader(tc.body)),
			}

			newAPIError := RelayErrorHandler(context.Background(), resp, false)
			require.NotNil(t, newAPIError)
			assert.Equal(t, tc.statusCode, newAPIError.StatusCode)
			assert.Equal(t, tc.wantMsg, newAPIError.Error())
			assert.Equal(t, tc.wantMsg, newAPIError.ToOpenAIError().Message)
			assert.Equal(t, tc.wantMsg, newAPIError.ToClaudeError().Message)
			assert.Equal(t, tc.wantLog, newAPIError.MaskSensitiveErrorWithStatusCode())
		})
	}
}

func TestNormalizeUpstreamQuotaError(t *testing.T) {
	t.Parallel()

	t.Run("rewrites upstream claude error", func(t *testing.T) {
		t.Parallel()

		apiErr := types.WithClaudeError(types.ClaudeError{
			Type:    "permission_error",
			Message: "用户额度不足, 剩余额度: $0.00",
		}, http.StatusForbidden)

		got := NormalizeUpstreamQuotaError(apiErr)
		require.NotNil(t, got)
		assert.Equal(t, UpstreamInsufficientQuotaMessage, got.Error())
		assert.Equal(t, UpstreamInsufficientQuotaMessage, got.ToOpenAIError().Message)
		assert.Equal(t, UpstreamInsufficientQuotaMessage, got.ToClaudeError().Message)
	})

	t.Run("keeps local insufficient quota error untouched", func(t *testing.T) {
		t.Parallel()

		const localMsg = "用户额度不足, 剩余额度: $0.10"
		apiErr := types.NewErrorWithStatusCode(errors.New(localMsg), types.ErrorCodeInsufficientUserQuota, http.StatusForbidden)

		got := NormalizeUpstreamQuotaError(apiErr)
		require.NotNil(t, got)
		assert.Equal(t, localMsg, got.Error())
		assert.Equal(t, localMsg, got.ToOpenAIError().Message)
	})
}

func TestNormalizeUpstreamQuotaTaskError(t *testing.T) {
	t.Parallel()

	upstreamErr := &taskdto.TaskError{
		Code:       "upstream_error",
		Message:    "status_code=403, 用户额度不足, 剩余额度: $0.00",
		StatusCode: http.StatusForbidden,
		Error:      errors.New("status_code=403, 用户额度不足, 剩余额度: $0.00"),
	}
	gotUpstream := NormalizeUpstreamQuotaTaskError(upstreamErr)
	require.NotNil(t, gotUpstream)
	assert.Equal(t, UpstreamInsufficientQuotaMessage, gotUpstream.Message)
	require.Error(t, gotUpstream.Error)
	assert.Equal(t, UpstreamInsufficientQuotaMessage, gotUpstream.Error.Error())

	const localMsg = "用户额度不足, 剩余额度: $0.00"
	localErr := &taskdto.TaskError{
		Code:       "insufficient_user_quota",
		Message:    localMsg,
		StatusCode: http.StatusForbidden,
		LocalError: true,
		Error:      errors.New(localMsg),
	}
	gotLocal := NormalizeUpstreamQuotaTaskError(localErr)
	require.NotNil(t, gotLocal)
	assert.Equal(t, localMsg, gotLocal.Message)
}

func withDebugEnabled(t *testing.T, enabled bool) {
	t.Helper()

	oldDebug := common.DebugEnabled
	common.DebugEnabled = enabled
	t.Cleanup(func() {
		common.DebugEnabled = oldDebug
	})
}
