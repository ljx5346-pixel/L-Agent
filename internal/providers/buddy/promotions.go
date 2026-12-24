// 本文件部分设计与实现翻译/借鉴自 JetHub（MIT License, Copyright (c) 2026 Jet）：
// src/buddy.ts 的 parsePromotions / promotionActiveNow。
package buddy

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

// promotionRate 是一条活动折算出的「该模型此刻的实际倍率」。
type promotionRate struct {
	// Free 表示该模型此刻免费（factor 为 0 且活动带时间窗口）。
	Free bool
	// Rate 是折扣倍率文本，仅在非免费时有意义。
	Rate string
}

// parsePromotions 从 /v3/config 的 data.modelPromotions 提取「模型 id → 此刻生效的倍率」。
//
// 真实结构是**数组**（不是对象），每项按 modelIds 关联而不是全局折扣。四个退化情形必须
// 逐一处理，每个都对应一条实测：
//   - 时段未到或已过（schedule）—— 跳过。`glm-5.2` 有两条互补活动（夜间 23:00–7:50 带
//     0.50x、白天只带角标），不看时段就会全天显示夜间折扣价，用户按折扣价预期却被按原价计费。
//   - 有效期已过（validFrom/validUntil）—— 跳过。
//   - enabled 为 false —— 已停用，跳过。
//   - 同模型命中多条 —— 取 priority 最高者。
//
// ⚠️ factor 为 0 是**免费**而不是「活动已结束」：实测 hy4-preview 的夜间活动是
// {discountedCredits:"0x", displayMode:"replace", factor:0}，它真的免费。早期把 0x 一律
// 当哨兵丢弃，于是「夜间免费」永远不显示。真正的「已结束」由有效期表达。
// 防御：**无任何时间窗口**的 factor 0 仍按占位跳过——免费额度必然限时。
func parsePromotions(record map[string]any, now time.Time) map[string]promotionRate {
	result := make(map[string]promotionRate)
	if record == nil {
		return result
	}
	items, ok := asArray(record["modelPromotions"])
	if !ok {
		return result
	}

	// 按 priority 升序处理，高优先级后写入即可覆盖低优先级。
	sorted := make([]map[string]any, 0, len(items))
	for _, item := range items {
		if entry, ok := asObject(item); ok {
			sorted = append(sorted, entry)
		}
	}
	sort.SliceStable(sorted, func(i, j int) bool {
		return promotionPriority(sorted[i]) < promotionPriority(sorted[j])
	})

	chosen := make(map[string]int, len(sorted))
	for _, item := range sorted {
		if enabled, ok := item["enabled"].(bool); ok && !enabled {
			continue
		}
		if !promotionActiveNow(item, now) {
			continue
		}
		discount, ok := asObject(item["discount"])
		if !ok {
			continue
		}

		factor, hasFactor := readNumber(discount, "factor")
		windowed := hasScheduleWindow(item["schedule"])

		var rate promotionRate
		if hasFactor && factor == 0 {
			// 免费额度必然限时；无窗口的 0x 视为「已结束」占位（保持旧行为）。
			if !windowed {
				continue
			}
			rate = promotionRate{Free: true}
		} else {
			text := normalizeDiscountedRate(readString(discount, "discountedCredits"))
			if text == "" || text == "x0" {
				continue
			}
			rate = promotionRate{Rate: text}
		}

		modelIDs, ok := asArray(item["modelIds"])
		if !ok {
			continue
		}
		priority := promotionPriority(item)
		for _, rawID := range modelIDs {
			id, ok := rawID.(string)
			if !ok || id == "" {
				continue
			}
			if previous, seen := chosen[id]; seen && previous > priority {
				continue
			}
			chosen[id] = priority
			result[id] = rate
		}
	}
	return result
}

// promotionPriority 读取活动优先级；缺失或非法按 0（最低）处理。
func promotionPriority(item map[string]any) int {
	value, ok := readNumber(item, "priority")
	if !ok {
		return 0
	}
	return int(value)
}

// hasScheduleWindow 判断活动是否带任何时间窗口（每日时段或有效期）。
func hasScheduleWindow(raw any) bool {
	schedule, ok := asObject(raw)
	if !ok {
		return false
	}
	if slots, ok := asArray(schedule["daily"]); ok && len(slots) > 0 {
		return true
	}
	return readString(schedule, "validFrom") != "" || readString(schedule, "validUntil") != ""
}

// promotionActiveNow 判断活动在 now 是否生效。
//
// 必须本地按时段推算，不能只看 enabled：enabled 只表示活动已启用，是否此刻打折由
// schedule 决定。时区不可解析时**不误杀**（宁可多显示一次折扣）。
func promotionActiveNow(item map[string]any, now time.Time) bool {
	schedule, ok := asObject(item["schedule"])
	if !ok {
		return true
	}

	if fromMs := parseTimeMs(readString(schedule, "validFrom")); fromMs > 0 && now.UnixMilli() < fromMs {
		return false
	}
	if untilMs := parseTimeMs(readString(schedule, "validUntil")); untilMs > 0 && now.UnixMilli() >= untilMs {
		return false
	}

	slots, ok := asArray(schedule["daily"])
	if !ok || len(slots) == 0 {
		return true
	}
	minutes, ok := zonedMinutes(now, readString(schedule, "timezone"))
	if !ok {
		return true
	}
	for _, raw := range slots {
		slot, ok := asObject(raw)
		if !ok {
			continue
		}
		start, startOK := parseHHMM(readString(slot, "start"))
		end, endOK := parseHHMM(readString(slot, "end"))
		if !startOK || !endOK {
			continue
		}
		// 支持跨零点区间（如 23:00–7:50）。
		if start <= end {
			if minutes >= start && minutes < end {
				return true
			}
		} else if minutes >= start || minutes < end {
			return true
		}
	}
	return false
}

// parseHHMM 解析 HH:MM 为当日分钟数；小时**可能不补零**（实测 7:50），故两位以内都认。
func parseHHMM(text string) (int, bool) {
	trimmed := strings.TrimSpace(text)
	parts := strings.Split(trimmed, ":")
	if len(parts) != 2 || len(parts[0]) == 0 || len(parts[0]) > 2 || len(parts[1]) != 2 {
		return 0, false
	}
	var hour, minute int
	if _, err := fmt.Sscanf(parts[0], "%d", &hour); err != nil {
		return 0, false
	}
	if _, err := fmt.Sscanf(parts[1], "%d", &minute); err != nil {
		return 0, false
	}
	if hour >= 24 || minute >= 60 || hour < 0 || minute < 0 {
		return 0, false
	}
	return hour*60 + minute, true
}

// zonedMinutes 返回指定时区「当前墙上时间」的当日分钟数。
//
// 用 IANA 时区名换算而不是硬编码 +8：活动时区由服务端下发（实测 Asia/Shanghai），
// 其它时区的活动按 +8 会算错时段。
func zonedMinutes(now time.Time, timezone string) (int, bool) {
	zone := firstNonEmpty(strings.TrimSpace(timezone), "Asia/Shanghai")
	location, err := time.LoadLocation(zone)
	if err != nil {
		return 0, false
	}
	local := now.In(location)
	return local.Hour()*60 + local.Minute(), true
}

// normalizeCreditsRate 把模型的 credits 文本归一化为 `x<数字>`。
//
// 与促销值的写法**相反**：模型的 credits 是 `"x0.29"`（x 在前），促销的 discountedCredits
// 是 `"0.50x"`（x 在后）。两者是同一后端的两套写法，早期只认前缀导致促销价全部静默丢失。
// 本函数两种都接受（对上游格式变更更鲁棒），输出统一为 x 前缀形态。
func normalizeCreditsRate(text string) string {
	return normalizeDiscountedRate(text)
}

// displayNameWithRate 把计费倍率拼进模型展示名。
//
// 倍率必须写在**展示名**里而不是描述里：宿主的选择菜单只渲染模型名、完全不读描述，
// 放进描述等于用户看不见。形态 `Deepseek-V4.1-Flash · x0.03`，促销期
// `GLM-5.3 · x0.79→x0.50`（箭头比「（促销 …）」短，适合窄菜单）。
// 展示名纯属展示，宿主的模型选择与持久化只用 id，故附加价格不会污染会话历史。
func displayNameWithRate(name, rate string, promotion promotionRate) string {
	if promotion.Free {
		return name + " · 免费"
	}
	discounted := promotion.Rate
	switch {
	case rate == "" && discounted == "":
		return name
	case rate == "":
		return name + " · " + discounted
	case discounted == "":
		return name + " · " + rate
	default:
		return name + " · " + rate + "→" + discounted
	}
}

// normalizeDiscountedRate 把促销倍率文本归一化为 `x<数字>`。
//
// 促销值是 `"0.50x"`（x 在后），而模型的 credits 是 `"x0.29"`（x 在前）；两种写法都接受，
// 以免上游统一写法时静默失效。已结束占位 `"0x"` 归一化后是 `x0`，由调用方排除。
func normalizeDiscountedRate(text string) string {
	head := strings.TrimSpace(text)
	if head == "" {
		return ""
	}
	if index := strings.IndexAny(head, " \t"); index >= 0 {
		head = head[:index]
	}
	lowered := strings.ToLower(head)
	if strings.HasPrefix(lowered, "x") {
		return "x" + trimRateDigits(lowered[1:])
	}
	if strings.HasSuffix(lowered, "x") {
		return "x" + trimRateDigits(lowered[:len(lowered)-1])
	}
	return ""
}

// trimRateDigits 取出倍率文本里的数字部分；不含数字时返回空串。
func trimRateDigits(text string) string {
	start, end := -1, -1
	for i, r := range text {
		isDigit := r >= '0' && r <= '9'
		isDot := r == '.'
		if isDigit || (isDot && start >= 0) {
			if start < 0 {
				start = i
			}
			end = i + 1
		}
	}
	if start < 0 {
		return ""
	}
	return text[start:end]
}
