package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"

	"github.com/QuantumNous/new-api/common"
	taskdto "github.com/QuantumNous/new-api/dto"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
)

func MidjourneyErrorWrapper(code int, desc string) *taskdto.MidjourneyResponse {
	return &taskdto.MidjourneyResponse{
		Code:        code,
		Description: common.PublicErrorText(desc),
	}
}

func MidjourneyErrorWithStatusCodeWrapper(code int, desc string, statusCode int) *taskdto.MidjourneyResponseWithStatusCode {
	return &taskdto.MidjourneyResponseWithStatusCode{
		StatusCode: statusCode,
		Response:   *MidjourneyErrorWrapper(code, desc),
	}
}

//// OpenAIErrorWrapper wraps an error into an OpenAIErrorWithStatusCode
//func OpenAIErrorWrapper(err error, code string, statusCode int) *dto.OpenAIErrorWithStatusCode {
//	text := err.Error()
//	lowerText := strings.ToLower(text)
//	if !strings.HasPrefix(lowerText, "get file base64 from url") && !strings.HasPrefix(lowerText, "mime type is not supported") {
//		if strings.Contains(lowerText, "post") || strings.Contains(lowerText, "dial") || strings.Contains(lowerText, "http") {
//			common.SysLog(fmt.Sprintf("error: %s", text))
//			text = "请求上游地址失败"
//		}
//	}
//	openAIError := dto.OpenAIError{
//		Message: text,
//		Type:    "new_api_error",
//		Code:    code,
//	}
//	return &dto.OpenAIErrorWithStatusCode{
//		Error:      openAIError,
//		StatusCode: statusCode,
//	}
//}
//
//func OpenAIErrorWrapperLocal(err error, code string, statusCode int) *dto.OpenAIErrorWithStatusCode {
//	openaiErr := OpenAIErrorWrapper(err, code, statusCode)
//	openaiErr.LocalError = true
//	return openaiErr
//}

func ClaudeErrorWrapper(err error, code string, statusCode int) *dto.ClaudeErrorWithStatusCode {
	text := common.PublicError(err).Error()
	lowerText := strings.ToLower(text)
	if !strings.HasPrefix(lowerText, "get file base64 from url") {
		if strings.Contains(lowerText, "post") || strings.Contains(lowerText, "dial") || strings.Contains(lowerText, "http") {
			common.SysLog(common.LogText("error: %s", text))
			text = "request to the upstream address failed"
		}
	}
	claudeError := types.ClaudeError{
		Message: text,
		Type:    "new_api_error",
	}
	return &dto.ClaudeErrorWithStatusCode{
		Error:      claudeError,
		StatusCode: statusCode,
	}
}

func ClaudeErrorWrapperLocal(err error, code string, statusCode int) *dto.ClaudeErrorWithStatusCode {
	claudeErr := ClaudeErrorWrapper(err, code, statusCode)
	claudeErr.LocalError = true
	return claudeErr
}

const UpstreamInsufficientQuotaMessage = "上游额度不足,联系管理员补充"

// isUpstreamInsufficientQuotaMessage 判断上游返回的错误状态码或文本是否命中
// “403 + 用户额度不足, 剩余额度:”特征，避免把上游额度不足误报为本地用户额度不足。
func isUpstreamInsufficientQuotaMessage(statusCode int, message string) bool {
	if !strings.Contains(message, "用户额度不足") || !strings.Contains(message, "剩余额度:") {
		return false
	}
	return statusCode == http.StatusForbidden || strings.Contains(message, "status_code=403")
}

// rewriteUpstreamQuotaError 将错误对象中的展示文案和底层错误同步替换为统一的上游额度提示，
// 确保日志、渠道禁用原因以及 OpenAI/Claude 协议响应保持一致。
func rewriteUpstreamQuotaError(err *types.NewAPIError) *types.NewAPIError {
	if err == nil {
		return nil
	}
	err.Err = errors.New(UpstreamInsufficientQuotaMessage)
	switch relayErr := err.RelayError.(type) {
	case types.OpenAIError:
		relayErr.Message = UpstreamInsufficientQuotaMessage
		err.RelayError = relayErr
	case types.ClaudeError:
		relayErr.Message = UpstreamInsufficientQuotaMessage
		err.RelayError = relayErr
	}
	return err
}

// NormalizeUpstreamQuotaError 在中继错误分流与日志记录前统一规范化来自上游的 403 额度不足错误。
// 仅处理 RelayErrorSource 为 "upstream" 的错误，避免误改本地用户的额度不足提示。
func NormalizeUpstreamQuotaError(err *types.NewAPIError) *types.NewAPIError {
	if err == nil || RelayErrorSource(err) != "upstream" {
		return err
	}
	if isUpstreamInsufficientQuotaMessage(err.StatusCode, err.Error()) {
		return rewriteUpstreamQuotaError(err)
	}
	switch relayErr := err.RelayError.(type) {
	case types.OpenAIError:
		if isUpstreamInsufficientQuotaMessage(err.StatusCode, relayErr.Message) {
			return rewriteUpstreamQuotaError(err)
		}
	case types.ClaudeError:
		if isUpstreamInsufficientQuotaMessage(err.StatusCode, relayErr.Message) {
			return rewriteUpstreamQuotaError(err)
		}
	}
	return err
}

// NormalizeUpstreamQuotaTaskError 对异步任务渠道返回的上游 403 额度不足错误进行同样替换，
// 跳过本地校验或预扣费产生的 LocalError。
func NormalizeUpstreamQuotaTaskError(taskErr *taskdto.TaskError) *taskdto.TaskError {
	if taskErr == nil || taskErr.LocalError {
		return taskErr
	}
	if isUpstreamInsufficientQuotaMessage(taskErr.StatusCode, taskErr.Message) ||
		(taskErr.Error != nil && isUpstreamInsufficientQuotaMessage(taskErr.StatusCode, taskErr.Error.Error())) {
		taskErr.Message = UpstreamInsufficientQuotaMessage
		taskErr.Error = errors.New(UpstreamInsufficientQuotaMessage)
	}
	return taskErr
}

func RelayErrorHandler(ctx context.Context, resp *http.Response, showBodyWhenFail bool) (newApiErr *types.NewAPIError) {
	newApiErr = types.InitOpenAIError(types.ErrorCodeBadResponseStatusCode, resp.StatusCode)

	responseBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return
	}
	CloseResponseBodyGracefully(resp)
	var errResponse dto.GeneralErrorResponse
	responseBodyText := string(responseBody)
	responseBodyPreview := common.LocalLogPreview(responseBodyText)
	buildErrWithBody := func(message string) error {
		if message == "" {
			return fmt.Errorf("bad response status code %d, body: %s", resp.StatusCode, responseBodyText)
		}
		return fmt.Errorf("bad response status code %d, message: %s, body: %s", resp.StatusCode, message, responseBodyText)
	}

	err = common.Unmarshal(responseBody, &errResponse)
	if err != nil {
		if isUpstreamInsufficientQuotaMessage(resp.StatusCode, responseBodyText) {
			return rewriteUpstreamQuotaError(types.NewOpenAIError(errors.New(UpstreamInsufficientQuotaMessage), types.ErrorCodeBadResponseStatusCode, resp.StatusCode))
		}
		if showBodyWhenFail {
			newApiErr.Err = buildErrWithBody("")
		} else {
			logger.LogError(ctx, common.LogText("bad response status code %d, body: %s", resp.StatusCode, responseBodyPreview))
			newApiErr.Err = fmt.Errorf("bad response status code %d", resp.StatusCode)
		}
		return
	}

	if common.GetJsonType(errResponse.Error) == "object" {
		// General format error (OpenAI, Anthropic, Gemini, etc.)
		oaiError := errResponse.TryToOpenAIError()
		if oaiError != nil {
			newApiErr = types.WithOpenAIError(*oaiError, resp.StatusCode)
			if isUpstreamInsufficientQuotaMessage(resp.StatusCode, newApiErr.Error()) || isUpstreamInsufficientQuotaMessage(resp.StatusCode, responseBodyText) {
				return rewriteUpstreamQuotaError(newApiErr)
			}
			if showBodyWhenFail {
				newApiErr.Err = buildErrWithBody(newApiErr.Error())
			}
			return
		}
	}
	message := errResponse.ToMessage()
	if isUpstreamInsufficientQuotaMessage(resp.StatusCode, message) || isUpstreamInsufficientQuotaMessage(resp.StatusCode, responseBodyText) {
		return rewriteUpstreamQuotaError(types.NewOpenAIError(errors.New(UpstreamInsufficientQuotaMessage), types.ErrorCodeBadResponseStatusCode, resp.StatusCode))
	}
	if message == "" {
		// The body parsed as JSON but carried no usable error message; log the
		// raw body so the upstream failure remains diagnosable.
		logger.LogError(ctx, common.LogText("bad response status code %d with empty error message, body: %s", resp.StatusCode, responseBodyPreview))
	}
	newApiErr = types.NewOpenAIError(errors.New(message), types.ErrorCodeBadResponseStatusCode, resp.StatusCode)
	if showBodyWhenFail {
		newApiErr.Err = buildErrWithBody(newApiErr.Error())
	}
	return
}

func ResetStatusCode(newApiErr *types.NewAPIError, statusCodeMappingStr string) {
	if newApiErr == nil {
		return
	}
	if statusCodeMappingStr == "" || statusCodeMappingStr == "{}" {
		return
	}
	statusCodeMapping := make(map[string]any)
	err := common.Unmarshal([]byte(statusCodeMappingStr), &statusCodeMapping)
	if err != nil {
		return
	}
	if newApiErr.StatusCode == http.StatusOK {
		return
	}
	codeStr := strconv.Itoa(newApiErr.StatusCode)
	if value, ok := statusCodeMapping[codeStr]; ok {
		intCode, ok := parseStatusCodeMappingValue(value)
		if !ok {
			return
		}
		newApiErr.StatusCode = intCode
	}
}

func parseStatusCodeMappingValue(value any) (int, bool) {
	switch v := value.(type) {
	case string:
		if v == "" {
			return 0, false
		}
		statusCode, err := strconv.Atoi(v)
		if err != nil {
			return 0, false
		}
		return statusCode, true
	case float64:
		if v != math.Trunc(v) {
			return 0, false
		}
		return int(v), true
	case int:
		return v, true
	case json.Number:
		statusCode, err := strconv.Atoi(v.String())
		if err != nil {
			return 0, false
		}
		return statusCode, true
	default:
		return 0, false
	}
}

func TaskErrorWrapperLocal(err error, code string, statusCode int) *taskdto.TaskError {
	openaiErr := TaskErrorWrapper(err, code, statusCode)
	openaiErr.LocalError = true
	return openaiErr
}

// TaskErrorWrapper masks the upstream addresses of the task channel in network
// errors; see common.MaskSensitiveInfo.
func TaskErrorWrapper(err error, code string, statusCode int, upstreamURLs ...string) *taskdto.TaskError {
	text := common.PublicError(err).Error()
	lowerText := strings.ToLower(err.Error())
	if strings.Contains(lowerText, "post") || strings.Contains(lowerText, "dial") || strings.Contains(lowerText, "http") {
		common.SysLog(common.LogText("error: %s", common.MaskSensitiveInfo(err.Error(), upstreamURLs...)))
		//text = "请求上游地址失败"
		text = common.MaskSensitiveInfo(text, upstreamURLs...)
	}
	//避免暴露内部错误
	taskError := &taskdto.TaskError{
		Code:       code,
		Message:    text,
		StatusCode: statusCode,
		Error:      err,
	}

	return taskError
}

// TaskErrorFromAPIError 将 PreConsumeBilling 返回的 NewAPIError 转换为 TaskError。
// 保留原始 NewAPIError（含错误码、skipRetry 与 recordErrorLog 语义），
// 并在错误来源为本机时标记 LocalError，避免被任务重试和渠道错误处理误判为上游失败。
func TaskErrorFromAPIError(apiErr *types.NewAPIError) *taskdto.TaskError {
	if apiErr == nil {
		return nil
	}
	cause := apiErr.Err
	if cause == nil {
		cause = errors.New(apiErr.Error())
	}
	return &taskdto.TaskError{
		Code:       string(apiErr.GetErrorCode()),
		Message:    common.PublicError(cause).Error(),
		StatusCode: apiErr.StatusCode,
		LocalError: RelayErrorSource(apiErr) == "local",
		Error:      apiErr,
	}
}
