// Package config loads perco-meal settings from config.yaml.
package config

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"time"

	"gopkg.in/yaml.v3"
)

// Meal binds a meal (screen key b/l/d) to a PERCo access template.
type Meal struct {
	Key        string `yaml:"key"`
	Name       string `yaml:"name"`
	TemplateID int    `yaml:"template_id"`
}

type Config struct {
	Perco struct {
		URL      string `yaml:"url"`
		Login    string `yaml:"login"`
		Password string `yaml:"password"`
	} `yaml:"perco"`
	Listen              string    `yaml:"listen"`
	DB                  string    `yaml:"db"`
	UTCOffsetHours      int       `yaml:"utc_offset_hours"`
	PollSeconds         int       `yaml:"poll_seconds"`
	StaffRefreshMinutes int       `yaml:"staff_refresh_minutes"`
	DeviceIDs           []int     `yaml:"device_ids"` // single-canteen form; ignored when canteens are set
	Meals               []Meal    `yaml:"meals"`      // single-canteen form; ignored when canteens are set
	Canteens            []Canteen `yaml:"canteens"`
	Users               []User    `yaml:"users"` // empty: no login, everyone sees everything (old behaviour)
	PassEventIDs        []int     `yaml:"pass_event_ids"`
	DenyEventIDs        []int     `yaml:"deny_event_ids"`
	DoorEventIDs        []int     `yaml:"door_event_ids"`
	ResetMonitor        struct {
		Enabled         bool  `yaml:"enabled"`
		EventIDs        []int `yaml:"event_ids"`
		LookbackMinutes int   `yaml:"lookback_minutes"`
	} `yaml:"reset_monitor"`
	BackupReset bool      `yaml:"backup_reset"`
	Blocking    Blocking  `yaml:"blocking"`
	SelfCheck   SelfCheck `yaml:"selfcheck"`
}

// SelfCheck configures the daily health checks: the service verifies at these local times that the
// controller is connected and in sync, nobody is left blocked by mistake and no card went missing.
type SelfCheck struct {
	Enabled bool     `yaml:"enabled"`
	Times   []string `yaml:"times"` // "HH:MM" in the PERCo server time zone
}

// Blocking configures one-pass-per-meal enforcement by temporarily blocking employees in PERCo.
// The mode itself (off/test/on) is switched from the dashboard and stored in the database.
type Blocking struct {
	ForceOff    bool    `yaml:"force_off"`     // hard kill switch: never block, whatever the dashboard says
	AdminPIN    string  `yaml:"admin_pin"`     // required for mode changes and manual unblocks
	TestUserIDs []int64 `yaml:"test_user_ids"` // employees blocked in "test" mode
	MaxHours    float64 `yaml:"max_hours"`     // no block outlives this, even if a meal window is mis-read
	// ReleaseAfterMinutes is how long after the end of the meal window a block is released.
	ReleaseAfterMinutes int `yaml:"release_after_minutes"`
	// ReleaseTimes ("HH:MM", empty list disables) are moments shortly before meals when the service lifts every
	// block it placed itself, so nobody meets a meal blocked by a leftover. Operators' blocks are left alone.
	ReleaseTimes []string `yaml:"release_times"`
}

// Canteen is one dining room: the readers at its entrance and the PERCo templates that are its meal windows.
// Meal keys (b, l, d, n, r) mean the same meal in every canteen: one pass per meal is counted plant-wide.
type Canteen struct {
	ID        int    `yaml:"id"`
	Name      string `yaml:"name"`
	DeviceIDs []int  `yaml:"device_ids"`
	Meals     []Meal `yaml:"meals"`
}

// User is a dashboard login. An admin sees every canteen and switches the blocking mode;
// an operator sees only the listed canteens.
type User struct {
	Login        string `yaml:"login"`
	PasswordHash string `yaml:"password_hash"` // from: perco-meal.exe hash-password
	Admin        bool   `yaml:"admin"`
	Canteens     []int  `yaml:"canteens"`
}

func Load(path string) (*Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	c := &Config{
		Listen:              ":8080",
		DB:                  "perco-meal.db",
		UTCOffsetHours:      5,
		PollSeconds:         2,
		StaffRefreshMinutes: 60,
		PassEventIDs:        []int{17},
		DoorEventIDs:        []int{31},
	}
	c.ResetMonitor.LookbackMinutes = 90
	c.Blocking.MaxHours = 16
	c.Blocking.ReleaseTimes = []string{"06:50", "11:50", "18:30"} // before breakfast, lunch, dinner
	c.SelfCheck.Enabled = true
	c.SelfCheck.Times = []string{"20:10", "06:30", "06:45"}
	if err := yaml.Unmarshal(raw, c); err != nil {
		return nil, fmt.Errorf("config.yaml: %w", err)
	}
	if c.Perco.URL == "" || c.Perco.Login == "" {
		return nil, errors.New("config.yaml: perco.url и perco.login обязательны")
	}
	if c.Blocking.ReleaseAfterMinutes <= 0 {
		c.Blocking.ReleaseAfterMinutes = 5
	}
	if c.Blocking.ReleaseAfterMinutes > 60 {
		return nil, errors.New("config.yaml: blocking.release_after_minutes — не больше 60")
	}
	for _, hm := range c.Blocking.ReleaseTimes {
		if _, err := time.Parse("15:04", hm); err != nil {
			return nil, fmt.Errorf("config.yaml: blocking.release_times: %q — нужен формат ЧЧ:ММ", hm)
		}
	}
	for _, t := range c.SelfCheck.Times {
		if _, err := time.Parse("15:04", t); err != nil {
			return nil, fmt.Errorf("config.yaml: selfcheck.times: %q — нужен формат ЧЧ:ММ", t)
		}
	}
	// Protect PERCo from an over-eager config: it hung under one request per second.
	c.PollSeconds = max(c.PollSeconds, 2)
	c.StaffRefreshMinutes = max(c.StaffRefreshMinutes, 30)
	if err := c.validate(); err != nil {
		return nil, fmt.Errorf("config.yaml: %w", err)
	}
	return c, nil
}

func (c *Config) validate() error {
	if len(c.Canteens) == 0 {
		if len(c.Meals) == 0 {
			return errors.New("не задан список meals")
		}
		if len(c.DeviceIDs) == 0 {
			return errors.New("не задан device_ids")
		}
		c.Canteens = c.AllCanteens()
	}
	ids := map[int]bool{}
	devs := map[int]int{}
	mealName := map[string]string{}
	for _, cn := range c.Canteens {
		if cn.ID <= 0 || ids[cn.ID] {
			return fmt.Errorf("canteens: id %d — нужен уникальный положительный номер", cn.ID)
		}
		ids[cn.ID] = true
		if cn.Name == "" {
			return fmt.Errorf("canteens: у столовой %d не задано name", cn.ID)
		}
		if len(cn.DeviceIDs) == 0 {
			return fmt.Errorf("canteens: у «%s» не задан device_ids", cn.Name)
		}
		if len(cn.Meals) == 0 {
			return fmt.Errorf("canteens: у «%s» не задан список meals", cn.Name)
		}
		for _, d := range cn.DeviceIDs {
			if other, dup := devs[d]; dup {
				return fmt.Errorf("canteens: устройство %d указано и в столовой %d, и в %d", d, other, cn.ID)
			}
			devs[d] = cn.ID
		}
		for _, m := range cn.Meals {
			if m.Key == "" || m.TemplateID == 0 {
				return fmt.Errorf("canteens: у «%s» приём пищи без key или template_id", cn.Name)
			}
			if n, ok := mealName[m.Key]; ok && n != m.Name {
				return fmt.Errorf("canteens: ключ %q назван и «%s», и «%s» — один ключ должен означать один приём пищи во всех столовых", m.Key, n, m.Name)
			}
			mealName[m.Key] = m.Name
		}
	}
	logins := map[string]bool{}
	for _, u := range c.Users {
		if u.Login == "" || logins[u.Login] {
			return fmt.Errorf("users: логин %q пустой или повторяется", u.Login)
		}
		logins[u.Login] = true
		if u.PasswordHash == "" {
			return fmt.Errorf("users: у %s не задан password_hash (perco-meal.exe hash-password)", u.Login)
		}
		if !u.Admin && len(u.Canteens) == 0 {
			return fmt.Errorf("users: у %s не указаны canteens", u.Login)
		}
		for _, id := range u.Canteens {
			if !ids[id] {
				return fmt.Errorf("users: у %s указана несуществующая столовая %d", u.Login, id)
			}
		}
	}
	return nil
}

// AllCanteens returns the configured canteens, or one canteen built from the old top-level
// device_ids and meals when none are configured.
func (c *Config) AllCanteens() []Canteen {
	if len(c.Canteens) > 0 {
		return c.Canteens
	}
	return []Canteen{{ID: 1, Name: "Столовая", DeviceIDs: c.DeviceIDs, Meals: c.Meals}}
}

// AllDeviceIDs lists the readers of every canteen.
func (c *Config) AllDeviceIDs() []int {
	var out []int
	for _, cn := range c.AllCanteens() {
		out = append(out, cn.DeviceIDs...)
	}
	return out
}

// CanteenOf returns the canteen whose entrance the device is, or 0.
func (c *Config) CanteenOf(deviceID int) int {
	for _, cn := range c.AllCanteens() {
		if slices.Contains(cn.DeviceIDs, deviceID) {
			return cn.ID
		}
	}
	return 0
}

// CanteenIDs lists the ids of every canteen in config order.
func (c *Config) CanteenIDs() []int {
	var out []int
	for _, cn := range c.AllCanteens() {
		out = append(out, cn.ID)
	}
	return out
}

// User finds a dashboard login.
func (c *Config) User(login string) (User, bool) {
	for _, u := range c.Users {
		if u.Login == login {
			return u, true
		}
	}
	return User{}, false
}

// Allowed returns the canteens the user may see.
func (c *Config) Allowed(u User) []int {
	if u.Admin {
		return c.CanteenIDs()
	}
	return u.Canteens
}

// Location is the PERCo server time zone; event time labels are in it.
func (c *Config) Location() *time.Location {
	return time.FixedZone(fmt.Sprintf("UTC%+d", c.UTCOffsetHours), c.UTCOffsetHours*3600)
}
