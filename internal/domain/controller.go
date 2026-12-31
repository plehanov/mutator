package domain

import "time"

// Controller меняет только допуск новых групп, не прерывая работающие.
// Сравнение скорости допустимо лишь для одного и того же однородного профиля.
type Controller struct {
	Target, Ceiling int
	Window          time.Duration
	Since           time.Time
	Completions     int
	Profile         string
	Mixed           bool
	PreviousRate    float64
	PreviousProfile string
	Probing         bool
	Cooldown        int
	Reason          string
}

func NewController(initial, max int, window time.Duration, now time.Time) *Controller {
	return &Controller{Target: initial, Ceiling: max, Window: window, Since: now, Reason: "initial conservative admission"}
}

func (c *Controller) Complete(profile string, success bool) {
	if !success {
		return
	}
	if c.Profile == "" {
		c.Profile = profile
	}
	if c.Profile != profile {
		c.Mixed = true
	}
	c.Completions++
}

func (c *Controller) Update(now time.Time, pressure bool) {
	elapsed := now.Sub(c.Since)
	if elapsed < c.Window {
		return
	}
	defer func() { c.Since = now; c.Completions = 0; c.Profile = ""; c.Mixed = false }()
	if pressure {
		if c.Target > 1 {
			c.Target--
		}
		c.Cooldown = 2
		c.Probing = false
		c.Reason = "resource pressure: reduce future admissions"
		return
	}
	if c.Cooldown > 0 {
		c.Cooldown--
		c.Reason = "cooldown after pressure or slower probe"
		return
	}
	comparable := !c.Mixed && c.Completions >= 3
	rate := float64(c.Completions) / elapsed.Seconds()
	if comparable && c.Probing && c.PreviousProfile == c.Profile && rate < c.PreviousRate*.95 {
		if c.Target > 1 {
			c.Target--
		}
		c.Cooldown = 2
		c.Probing = false
		c.Reason = "comparable throughput decreased: revert probe"
		return
	}
	if comparable {
		c.PreviousRate, c.PreviousProfile = rate, c.Profile
	} else {
		c.PreviousRate, c.PreviousProfile = 0, ""
	}
	if c.Target < c.Ceiling {
		c.Target++
		c.Probing = comparable
		c.Reason = "resource-safe exploration; throughput optimum is not proven"
	} else {
		c.Reason = "configured parallel ceiling reached"
	}
}
