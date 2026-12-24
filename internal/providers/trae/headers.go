// Trae 请求头构造。
//
// 翻译自 JetHub（MIT License, Copyright (c) 2026 Jet）的 src/trae.ts
// （`traeSOLOHeaders` / `traeUgHeaders`）。
//
// 三处同名令牌（`Authorization` / `X-Cloudide-Token` / `X-Ide-Token`）必须都带：
// 实测缺任一个都可能被上游拒绝。`X-Device-Id` 必须是 **15 位纯数字** ——
// 32 位 hex 或 16 位数字会被上游秒拒为 `code=4011`（伪装成限流），故这里对非 15 位
// 数字的凭据统一走派生函数，保证每账号确定性稳定、多账号互异。
package trae

// soloHeaders 构造对话与模型目录端点的请求头。
//
// stream 决定 `Accept`：流式对话要 `text/event-stream`，目录要 `application/json`。
func soloHeaders(cred traeCredential, stream bool) map[string]string {
	accept := "application/json"
	if stream {
		accept = "text/event-stream"
	}
	headers := map[string]string{
		"Content-Type":         "application/json",
		"Accept":               accept,
		"User-Agent":           productUserAgent,
		"Authorization":        "Cloud-IDE-JWT " + cred.AccessToken,
		"X-Cloudide-Token":     cred.AccessToken,
		"X-Ide-Token":          cred.AccessToken,
		"X-Uid":                cred.UID,
		"X-App-Id":             appID,
		"X-App-Version":        "default",
		"X-Ide-Version":        ideVersion,
		"X-Ide-Version-Code":   ideVersionCode,
		"X-App-Version-Code":   ideVersionCode,
		"X-Ide-Version-Type":   "stable",
		"X-Device-Type":        "macos",
		"X-OS-Version":         "macOS 15.7.4",
		"X-Device-Brand":       "Apple",
		"Request-Traffic-Type": "prod",
	}
	if cred.MachineID != "" {
		headers["X-Machine-Id"] = cred.MachineID
	}
	if cred.DeviceID != "" {
		headers["X-Device-Id"] = deviceHeaderID(cred)
	}
	return headers
}

// deviceHeaderID 返回对话端点要求的 15 位纯数字设备号。
//
// 只有凭据里的 device_id 恰好是 15 位数字时才原样使用；否则按 user_id 派生 ——
// 与积分端点上报的是同一套设备身份，避免「对话一个设备、积分另一个设备」。
func deviceHeaderID(cred traeCredential) string {
	if len(cred.DeviceID) == 15 && isAllDigits(cred.DeviceID) {
		return cred.DeviceID
	}
	seed := cred.UID
	if seed == "" {
		seed = cred.DeviceID
	}
	return deriveDeviceID15(seed)
}

// ugHeaders 构造积分/额度端点的请求头。
//
// 积分端点用的是简化头族（不含 `X-App-Id` 等对话专用头），但**必须**带完整 UA：
// 精简头实测会被判异常调用。
func ugHeaders(cred traeCredential) map[string]string {
	headers := map[string]string{
		"Content-Type":  "application/json",
		"Accept":        "application/json",
		"User-Agent":    checkinUserAgent,
		"Authorization": "Cloud-IDE-JWT " + cred.AccessToken,
		"X-User-Region": "CN",
	}
	if cred.DeviceID != "" {
		headers["X-Device-Id"] = deviceHeaderID(cred)
	}
	return headers
}

// isAllDigits 判断字符串是否全为 ASCII 数字。
func isAllDigits(text string) bool {
	if text == "" {
		return false
	}
	for _, char := range text {
		if char < '0' || char > '9' {
			return false
		}
	}
	return true
}
