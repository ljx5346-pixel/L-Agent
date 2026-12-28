package ledger

import (
	"math"
	"testing"
	"time"
)

// 回归测试：此前 reconcile() 将未拷贝的 packages map 直接传入 reconcilePackages()，
// 后者就地 delete 后再赋值回 previous.packages，导致第 3 次采样把账号历史上所有有效包
// 的累计已用额（total - remaining）整包叠加进 used（实测把一次 1 积分任务算成 3464.09）。
func TestReconcilerMultipleSamplesDoNotCountHistoricalUsedAsNewPackages(t *testing.T) {
	now := time.Date(2026, 12, 28, 16, 15, 0, 0, time.UTC)
	buddyExp := now.Add(15 * 24 * time.Hour).UnixMilli()
	traeExp := now.Add(5 * 24 * time.Hour).UnixMilli()
	rec := NewReconciler(func() time.Time { return now })

	snap := func(buddyRem, traeRem float64) CreditSnapshot {
		return CreditSnapshot{
			"buddy": {{
				AccountID: "buddy-9fba65e0",
				Total:     buddyRem,
				Packages: []CreditPackage{{
					Name:      "Buddy AI个人拉新权益包",
					Remaining: buddyRem,
					Total:     3600,
					Active:    true,
					ExpiresAt: buddyExp,
				}},
			}},
			"trae": {{
				AccountID: "trae-053dc90a",
				Total:     traeRem,
				Packages: []CreditPackage{{
					Name:      "每月登录赠送",
					Remaining: traeRem,
					Total:     2850,
					Active:    true,
					ExpiresAt: traeExp,
				}},
			}},
		}
	}

	// 第 1 次：基线（历史上 buddy 已用 1711.48，trae 已用 1233.14）
	rec.Sample(snap(1888.52, 1616.86))
	// 第 2 次（2 分钟后）：无任何消耗
	now = now.Add(2 * time.Minute)
	rec.Sample(snap(1888.52, 1616.86))
	// 第 3 次（4 分钟后）：buddy 消耗 0.42，trae 无消耗
	now = now.Add(2 * time.Minute)
	rec.Sample(snap(1888.10, 1616.86))
	// 第 4 次（6 分钟后）：无消耗
	now = now.Add(2 * time.Minute)
	rec.Sample(snap(1888.10, 1616.86))

	used, expired := rec.Totals()
	if math.Abs(used-0.42) > 1e-6 || expired != 0 {
		t.Fatalf("Totals() = (used=%.2f, expired=%.2f), want (0.42, 0)", used, expired)
	}

	// 只按实际用过的渠道过滤：只看 trae 应为 0，只看 buddy 应为 0.42
	if u, _, n := rec.TotalsFor([]string{"trae"}); u != 0 || n != 1 {
		t.Fatalf("TotalsFor([trae]) = (%.2f, n=%d), want (0, 1)", u, n)
	}
	if u, _, n := rec.TotalsFor([]string{"buddy"}); math.Abs(u-0.42) > 1e-6 || n != 1 {
		t.Fatalf("TotalsFor([buddy]) = (%.2f, n=%d), want (0.42, 1)", u, n)
	}
}
