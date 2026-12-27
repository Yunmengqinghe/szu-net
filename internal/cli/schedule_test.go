package cli

import (
	"context"
	"errors"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"szu-net/internal/config"
	"szu-net/internal/srun"
)

// 以秒计时，分别记录只读状态查询和真实的登录尝试。
func TestRetryScheduleWithInterval(t *testing.T) {
	for _, tc := range []struct {
		name, interval string
		limitAt        int
		limit          time.Duration
		editAt         int
		newInterval    string
		checks, logins []int
	}{
		{"限频不放大退避", "15m", 1, 5 * time.Minute, 0, "", nil, []int{0, 300, 340, 420}},
		{"限频和周期同时到期", "5m", 1, 5 * time.Minute, 0, "", nil, []int{0, 300, 320, 360}},
		{"限频跨两个周期", "5m", 2, 10 * time.Minute, 0, "", []int{0, 20, 300, 600, 620, 640}, []int{0, 20, 620, 640}},
		{"限频落在预留时间", "5m5s", 1, 5 * time.Minute, 0, "", nil, []int{0, 305, 325}},
		{"限频跨周期且落在预留时间", "5m5s", 1, 10 * time.Minute, 0, "", []int{0, 305, 610, 630}, []int{0, 610, 630}},
		{"限频中调长周期", "5m", 1, 10 * time.Minute, 60, "15m", nil, []int{0, 600, 640}},
		{"限频中调短周期", "15m", 1, 10 * time.Minute, 60, "5m", []int{0, 300, 600, 620}, []int{0, 600, 620}},
		{"退避中调长周期", "5m", 0, 0, 160, "15m", nil, []int{0, 20, 60, 140, 300, 600}},
		{"退避中调短周期", "15m", 0, 0, 160, "5m5s", nil, []int{0, 20, 60, 140, 305, 325}},
		{"退避长于限频", "15m", 3, 10 * time.Second, 0, "", nil, []int{0, 20, 60, 140, 300}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := configFile(t, "login: {interval: "+tc.interval+"}")
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				ctx, cancel := context.WithTimeout(t.Context(), time.Duration(tc.logins[len(tc.logins)-1]+1)*time.Second)
				defer cancel()
				if tc.editAt > 0 {
					time.AfterFunc(time.Duration(tc.editAt)*time.Second, func() {
						if _, err := config.LoadAndSave(path, config.Overrides{Interval: &tc.newInterval}); err != nil {
							t.Error(err)
						}
					})
				}
				var checks, logins []int
				client := fake{status: func(context.Context) (srun.State, error) {
					checks = append(checks, int(time.Since(start)/time.Second))
					return srun.Offline, nil
				}, login: func(context.Context) (srun.Result, error) {
					logins = append(logins, int(time.Since(start)/time.Second))
					if len(logins) == tc.limitAt {
						return "", &srun.AuthError{Kind: srun.RateLimited, RetryAfter: tc.limit}
					}
					return "", errors.New("模拟临时故障")
				}}
				code, _, _ := execute(ctx, client, "-c", path)
				wantChecks := tc.checks
				if wantChecks == nil {
					wantChecks = tc.logins
				}
				if code != 130 || !slices.Equal(checks, wantChecks) || !slices.Equal(logins, tc.logins) {
					t.Fatalf("退出码 %d，查询 %v，期望 %v，登录 %v，期望 %v", code, checks, wantChecks, logins, tc.logins)
				}
			})
		})
	}
}

// 限频中的正常检查也可能卡住，不能占用下一周期的登录时间。
func TestSlowCheckDuringRateLimit(t *testing.T) {
	path := configFile(t, "login: {interval: 5m}")
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 621*time.Second)
		defer cancel()
		start := time.Now()
		var checks, logins []int
		client := fake{status: func(ctx context.Context) (srun.State, error) {
			checks = append(checks, int(time.Since(start)/time.Second))
			if len(checks) == 2 {
				<-ctx.Done()
				if time.Since(start) != 590*time.Second {
					t.Fatal(time.Since(start))
				}
				return srun.Unknown, ctx.Err()
			}
			return srun.Offline, nil
		}, login: func(context.Context) (srun.Result, error) {
			logins = append(logins, int(time.Since(start)/time.Second))
			if len(logins) == 1 {
				return "", &srun.AuthError{Kind: srun.RateLimited, RetryAfter: 10 * time.Minute}
			}
			return "", errors.New("模拟临时故障")
		}}
		code, _, _ := execute(ctx, client, "-c", path)
		if code != 130 || !slices.Equal(checks, []int{0, 300, 600, 620}) || !slices.Equal(logins, []int{0, 600, 620}) {
			t.Fatal(code, checks, logins)
		}
	})
}

func TestStopWhileWaitingForRetry(t *testing.T) {
	for _, limit := range []time.Duration{0, 10 * time.Minute} {
		t.Run(limit.String(), func(t *testing.T) {
			path := configFile(t, "login: {interval: 5m}")
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
				defer cancel()
				time.AfterFunc(time.Second, func() {
					if code, _, diag := execute(ctx, fake{}, "-c", path, "-t", "0"); code != 0 {
						t.Error(code, diag)
					}
				})
				calls := 0
				client := fake{login: func(context.Context) (srun.Result, error) {
					calls++
					if limit > 0 {
						return "", &srun.AuthError{Kind: srun.RateLimited, RetryAfter: limit}
					}
					return "", errors.New("模拟临时故障")
				}}
				code, _, _ := execute(ctx, client, "-c", path)
				if code != 0 || calls != 1 || busy(path) {
					t.Fatal(code, calls)
				}
			})
		})
	}
}
