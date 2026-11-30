package responsible

import (
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

// Kind identifies the responsible-gambling limit a record applies to.
type Kind int16

const (
	KindDeposit         Kind = 1
	KindLoss            Kind = 2
	KindWager           Kind = 3
	KindSessionDuration Kind = 4
	KindDailyDuration   Kind = 5
)

// Period is the window a limit is measured over.
type Period int16

const (
	PeriodDay     Period = 1
	PeriodWeek    Period = 2
	PeriodMonth   Period = 3
	PeriodSession Period = 4
)

// Violation is a player-facing rejection of a betting or deposit action. Code is
// the stable machine-readable identifier; Detail is the optional human message.
type Violation struct {
	Code       string
	HTTPStatus int
	Detail     string
}

// Error implements error and returns the stable code, so callers can match on
// the error text without leaking the detail.
func (v *Violation) Error() string { return v.Code }

// Message returns the human-readable detail, falling back to the code when no
// detail was set.
func (v *Violation) Message() string {
	if v.Detail != "" {
		return v.Detail
	}
	return v.Code
}

// HelpResource is a support contact shown next to reminders. URL must be empty
// or https; Phone is used when no web resource exists.
type HelpResource struct {
	Label string `json:"label"`
	URL   string `json:"url,omitempty"`
	Phone string `json:"phone,omitempty"`
}

// Limit is a player-set limit value in minor units (or seconds for duration
// limits) for one Kind and Period. Remaining is the unused quota (value - used)
// for the limit's period, computed by Status with the same usage queries as
// enforcement; it is negative when the player is over the limit and nil only
// when no usage snapshot was taken.
type Limit struct {
	Kind      Kind   `json:"kind"`
	Period    Period `json:"period"`
	Value     int64  `json:"value"`
	Remaining *int64 `json:"remaining"`
}

// Reminder records a reminder that was delivered to a player.
type Reminder struct {
	ID        string    `json:"id"`
	Kind      string    `json:"kind"`
	CreatedAt time.Time `json:"created_at"`
}

// Config carries the responsible-gambling tuning that is read once at startup.
// LossReminderMinor and HelpResources are never nil.
type Config struct {
	// LimitIncreaseDelay is how long an increase of a limit stays pending.
	LimitIncreaseDelay time.Duration
	// SessionActiveWindow is how long after the last heartbeat a session still
	// counts as active.
	SessionActiveWindow time.Duration
	// HeartbeatMaxGap is the maximum gap between client heartbeats.
	HeartbeatMaxGap time.Duration
	// OnlineReminder is the play duration after which an online reminder is
	// sent. Zero disables online reminders.
	OnlineReminder time.Duration
	// LossReminderMinor maps currency to the net loss in minor units that
	// triggers a loss reminder.
	LossReminderMinor map[string]int64
	// HelpResources maps region to support resources shown with reminders.
	HelpResources map[string][]HelpResource
}

// ConfigFromEnv reads the responsible-gambling configuration from environment
// variables through getenv. Unset or empty variables keep their defaults:
// 24h limit-increase delay, 5m session window, 2m heartbeat gap, 4h online
// reminder, no loss reminders and no help resources.
//
// Recognised variables:
//
//	RG_REMINDER_ONLINE_HOURS      integer hours >= 0; 0 disables
//	RG_REMINDER_LOSS              JSON object currency -> int64 minor units
//	RG_HELP_RESOURCES             JSON object region -> []HelpResource
//	RG_SESSION_ACTIVE_WINDOW      Go duration
//	RG_HEARTBEAT_MAX_GAP          Go duration
//
// Invalid values return an error naming the offending variable. Help resource
// URLs must be empty or https; whether an empty resource set is acceptable in
// production is checked by the command at startup, not here.
func ConfigFromEnv(getenv func(string) string) (Config, error) {
	cfg := Config{
		LimitIncreaseDelay:  24 * time.Hour,
		SessionActiveWindow: 5 * time.Minute,
		HeartbeatMaxGap:     2 * time.Minute,
		OnlineReminder:      4 * time.Hour,
		LossReminderMinor:   map[string]int64{},
		HelpResources:       map[string][]HelpResource{},
	}

	if raw := strings.TrimSpace(getenv("RG_REMINDER_ONLINE_HOURS")); raw != "" {
		hours, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			return Config{}, fmt.Errorf("responsible: RG_REMINDER_ONLINE_HOURS %q: %w", raw, err)
		}
		if hours < 0 {
			return Config{}, fmt.Errorf("responsible: RG_REMINDER_ONLINE_HOURS %q: must be >= 0", raw)
		}
		if hours > int64(math.MaxInt64/time.Hour) {
			return Config{}, fmt.Errorf("responsible: RG_REMINDER_ONLINE_HOURS %q: out of range", raw)
		}
		cfg.OnlineReminder = time.Duration(hours) * time.Hour
	}

	if raw := strings.TrimSpace(getenv("RG_REMINDER_LOSS")); raw != "" {
		loss := map[string]int64{}
		if err := json.Unmarshal([]byte(raw), &loss); err != nil {
			return Config{}, fmt.Errorf("responsible: RG_REMINDER_LOSS: %w", err)
		}
		for currency, amount := range loss {
			if strings.TrimSpace(currency) == "" {
				return Config{}, fmt.Errorf("responsible: RG_REMINDER_LOSS: empty currency")
			}
			if amount < 0 {
				return Config{}, fmt.Errorf("responsible: RG_REMINDER_LOSS: %s: amount %d must be >= 0", currency, amount)
			}
		}
		cfg.LossReminderMinor = loss
	}

	if raw := strings.TrimSpace(getenv("RG_HELP_RESOURCES")); raw != "" {
		resources := map[string][]HelpResource{}
		if err := json.Unmarshal([]byte(raw), &resources); err != nil {
			return Config{}, fmt.Errorf("responsible: RG_HELP_RESOURCES: %w", err)
		}
		for region, list := range resources {
			for i, res := range list {
				if res.URL != "" && !strings.HasPrefix(res.URL, "https://") {
					return Config{}, fmt.Errorf("responsible: RG_HELP_RESOURCES: %s[%d]: url %q must be empty or https", region, i, res.URL)
				}
			}
		}
		cfg.HelpResources = resources
	}

	if d, err := durationEnv(getenv, "RG_SESSION_ACTIVE_WINDOW"); err != nil {
		return Config{}, err
	} else if d != 0 {
		cfg.SessionActiveWindow = d
	}

	if d, err := durationEnv(getenv, "RG_HEARTBEAT_MAX_GAP"); err != nil {
		return Config{}, err
	} else if d != 0 {
		cfg.HeartbeatMaxGap = d
	}

	return cfg, nil
}

// durationEnv parses an optional positive Go duration from the environment.
// Unset or empty values return 0, meaning "keep the default".
func durationEnv(getenv func(string) string, key string) (time.Duration, error) {
	raw := strings.TrimSpace(getenv(key))
	if raw == "" {
		return 0, nil
	}
	d, err := time.ParseDuration(raw)
	if err != nil {
		return 0, fmt.Errorf("responsible: %s %q: %w", key, raw, err)
	}
	if d <= 0 {
		return 0, fmt.Errorf("responsible: %s %q: must be > 0", key, raw)
	}
	return d, nil
}
