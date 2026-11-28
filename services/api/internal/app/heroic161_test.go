package app

import (
	"fmt"
	"testing"
	"time"
)

// The day's superboss pairs: four, one per difficulty, two different bosses of its range each, on a map of
// heroicMaps, the same all day.
func TestHeroicMissions(t *testing.T) {
	for day := int64(20000); day < 20400; day++ {
		ms := heroicMissions(day)
		if len(ms) != 4 {
			t.Fatalf("day %d: %d missions", day, len(ms))
		}
		for i, m := range ms {
			d := heroicDifficulties[i]
			a, b := m.bossIds[0], m.bossIds[1]
			if a == b || a < int64(d.from) || a > int64(d.to) || b < int64(d.from) || b > int64(d.to) {
				t.Fatalf("day %d, difficulty %d: bosses %d %d", day, i, a, b)
			}
			found := false
			for _, id := range heroicMaps {
				found = found || id == m.mapID
			}
			if !found {
				t.Fatalf("day %d: map %d", day, m.mapID)
			}
		}
		if fmt.Sprint(heroicMissions(day)) != fmt.Sprint(ms) {
			t.Fatalf("day %d: not the same twice", day)
		}
	}
}

// A superboss pair fought on the PvP server: the arena lists today's pairs; the first win of the day gives
// the difficulty's awards and closes the superbosses until tomorrow, a defeat counts, a cancelled battle
// gives the battle back.
func TestHeroic161(t *testing.T) {
	srv, d, v := newServer(t)
	alice := v.Users["alice"]
	h := map[string]string{"X-TCP-SESSION": alice.Tcp, "X-SESSION-KEY": alice.SessionKey}
	now := time.Now().Unix()
	d.Exec(`update wormix_users_battle_info set battles_count = 5, last_battle_time = ? where user_id = 1`, now)
	d.Exec(`update wormix_user_profiles set money = 1000, real_money = 10 where user_id = 1`)

	arena := func() map[string]any {
		t.Helper()
		st, j := call(t, srv, "POST", "/api/internal/game/get_arena", map[string]any{"ReturnUsersProfiles": false}, h)
		if st != 200 || j["type"] != "ArenaResult" {
			t.Fatalf("get_arena: %d %v", st, j)
		}
		return j["data"].(map[string]any)
	}
	a := arena()
	missions, _ := a["HeroicMissions"].([]any)
	if len(missions) != 4 || a["SuperBossAvailable"] != true {
		t.Fatalf("arena: %v", a)
	}
	if p, _ := a["HeroicProgress"].([]any); len(p) != 4 {
		t.Fatalf("progress: %v", a["HeroicProgress"])
	}
	if aw, _ := a["HeroicAwards"].([]any); len(aw) != 4 {
		t.Fatalf("awards: %v", a["HeroicAwards"])
	}
	hard := missions[2].(map[string]any)["BossIds"].([]any)
	pair := []any{hard[1], hard[0]} // any order

	state := func(ids []any) string {
		t.Helper()
		st, j := call(t, srv, "POST", "/api/internal/pvp/coop_state", map[string]any{"MissionId": ids[0], "MissionIds": ids}, h)
		if st != 200 {
			t.Fatalf("coop_state: %d %v", st, j)
		}
		return fmt.Sprint(j["data"].(map[string]any)["State"])
	}
	if s := state(pair); s != "0" {
		t.Fatalf("today's pair: state %s", s)
	}
	if s := state([]any{99, 98}); s != "2" {
		t.Fatalf("not a pair of today: state %s", s)
	}

	start := func(battle int, ids []any) int {
		t.Helper()
		st, _ := call(t, srv, "POST", "/api/internal/pvp/start_battle", map[string]any{"BattleId": battle, "Wager": 0, "Reagents": []int{1}, "MissionId": ids[0], "MissionIds": ids}, h)
		return st
	}
	end := func(battle, result int) {
		t.Helper()
		st, j := call(t, srv, "POST", "/api/internal/pvp/end_battle", map[string]any{"BattleId": battle, "Result": result}, h)
		if st != 200 || j["Status"] != "OK" {
			t.Fatalf("end_battle: %d %v", st, j)
		}
	}
	var battles, money, real int64
	read := func() {
		d.QueryRow(`select battles_count from wormix_users_battle_info where user_id = 1`).Scan(&battles)
		d.QueryRow(`select money, real_money from wormix_user_profiles where user_id = 1`).Scan(&money, &real)
	}

	if st := start(601, []any{99, 98}); st != 422 {
		t.Fatalf("start of another pair: %d", st)
	}
	// A defeat.
	if st := start(601, pair); st != 200 {
		t.Fatalf("start: %d", st)
	}
	end(601, -1)
	read()
	if battles != 4 || money != 1000 {
		t.Fatalf("defeat: battles %d, money %d", battles, money)
	}
	// Cancelled: the battle back.
	start(602, pair)
	end(602, 0)
	read()
	if battles != 4 {
		t.Fatalf("cancelled: battles %d, want 4", battles)
	}
	// The first win: the hard awards (160 money, 1 ruby, 80 experience; a level the experience gives may add
	// its own awards).
	start(603, pair)
	end(603, 1)
	read()
	if money < 1160 || real < 11 {
		t.Fatalf("win: money %d, real money %d; want at least 1160, 11", money, real)
	}
	won := money
	a = arena()
	if a["SuperBossAvailable"] != false {
		t.Fatalf("after the win: %v", a["SuperBossAvailable"])
	}
	p := a["HeroicProgress"].([]any)[2].(map[string]any)
	if fmt.Sprint(p["DefeatCount"], p["WinCount"]) != "1 1" {
		t.Fatalf("progress: %v", p)
	}
	// A second win the same day: counted, no awards.
	start(604, pair)
	end(604, 1)
	read()
	if money != won {
		t.Fatalf("second win: money %d, want %d (no awards)", money, won)
	}
}
