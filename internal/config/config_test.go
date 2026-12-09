package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const head = "perco: {url: http://x, login: l}\n"

func load(t *testing.T, body string) (*Config, error) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(p, []byte(head+body), 0o644); err != nil {
		t.Fatal(err)
	}
	return Load(p)
}

func TestLoadOldFormatIsOneCanteen(t *testing.T) {
	c, err := load(t, "device_ids: [2]\nmeals: [{key: b, name: Завтрак, template_id: 3}]\n")
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Canteens) != 1 || c.Canteens[0].ID != 1 || !slices.Equal(c.AllDeviceIDs(), []int{2}) {
		t.Fatalf("canteens: %+v", c.Canteens)
	}
	if len(c.Users) != 0 {
		t.Fatal("no users expected")
	}
}

const three = `canteens:
  - {id: 1, name: Столовая №1, device_ids: [2], meals: [{key: b, name: Завтрак, template_id: 3}]}
  - {id: 2, name: Столовая №2, device_ids: [7, 8], meals: [{key: b, name: Завтрак, template_id: 13}]}
  - {id: 3, name: Столовая №3, device_ids: [9], meals: [{key: b, name: Завтрак, template_id: 3}]}
`

func TestLoadCanteensAndUsers(t *testing.T) {
	c, err := load(t, three+`users:
  - {login: admin, password_hash: h, admin: true}
  - {login: user1, password_hash: h, canteens: [1]}
  - {login: user2, password_hash: h, canteens: [2, 3]}
`)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(c.AllDeviceIDs(), []int{2, 7, 8, 9}) || c.CanteenOf(8) != 2 || c.CanteenOf(5) != 0 {
		t.Fatalf("devices: %v", c.AllDeviceIDs())
	}
	a, _ := c.User("admin")
	u2, _ := c.User("user2")
	if !slices.Equal(c.Allowed(a), []int{1, 2, 3}) || !slices.Equal(c.Allowed(u2), []int{2, 3}) {
		t.Fatal("allowed canteens")
	}
}

func TestLoadRejects(t *testing.T) {
	cases := map[string]string{
		"указано и в столовой": `canteens:
  - {id: 1, name: A, device_ids: [2], meals: [{key: b, name: Завтрак, template_id: 3}]}
  - {id: 2, name: B, device_ids: [2], meals: [{key: b, name: Завтрак, template_id: 3}]}
`,
		"несуществующая столовая": three + "users: [{login: u, password_hash: h, canteens: [4]}]\n",
		"не указаны canteens":     three + "users: [{login: u, password_hash: h}]\n",
		"password_hash":           three + "users: [{login: u, canteens: [1]}]\n",
		"один ключ": `canteens:
  - {id: 1, name: A, device_ids: [2], meals: [{key: b, name: Завтрак, template_id: 3}]}
  - {id: 2, name: B, device_ids: [3], meals: [{key: b, name: Обед, template_id: 4}]}
`,
		"device_ids": "meals: [{key: b, name: Завтрак, template_id: 3}]\n",
	}
	for want, body := range cases {
		if _, err := load(t, body); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("want error with %q, got %v", want, err)
		}
	}
}
