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
			in := func(x int64) bool {
				for _, y := range d.bosses {
					if x == y {
						return true
					}
				}
				return false
			}
			if a == b || !in(a) || !in(b) {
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

// Solo play of the 1.61.7 client: a superboss pair fought in its local battle (StartBattle of the pair's first
// boss, EndBattle Type 1) counts as the pair, not as the solo boss; a co-op boss (101+) fought alone moves
// the co-op progress on.
func TestSolo161(t *testing.T) {
	srv, d, v := newServer(t)
	alice := v.Users["alice"]
	h := map[string]string{"X-TCP-SESSION": alice.Tcp, "X-SESSION-KEY": alice.SessionKey}
	d.Exec(`update wormix_users_battle_info set battles_count = 5, last_battle_time = ?, last_mission_id = 31, last_coop_mission_id = 100 where user_id = 1`, time.Now().Unix())
	d.Exec(`update wormix_worms_data set level = 26 where owner_id = 1`)
	d.Exec(`update wormix_user_profiles set money = 1000, real_money = 10 where user_id = 1`)

	battle := func(mid, typ, result int, client bool) (int, map[string]any) {
		t.Helper()
		body := map[string]any{"MissionId": mid}
		if client {
			body["Client"] = 161
		}
		st, j := call(t, srv, "POST", "/api/internal/game/start_battle", body, h)
		if st != 200 {
			return st, j
		}
		bid := int(j["data"].(map[string]any)["BattleId"].(float64))
		end := map[string]any{"Result": bid + result, "Type": typ, "ExpBonus": 0, "BattleId": bid, "MissionId": mid,
			"Items": []any{}, "CollectedReagents": []any{}}
		if client {
			end["Client"] = 161
		}
		st, j = call(t, srv, "POST", "/api/internal/game/end_battle", end, h)
		if st != 200 || fmt.Sprint(j["Status"]) != "OK" {
			t.Fatalf("end %d: %d %v", mid, st, j)
		}
		return st, j
	}
	var money, real, last, coop int64
	read := func() {
		d.QueryRow(`select money, real_money from wormix_user_profiles where user_id = 1`).Scan(&money, &real)
		d.QueryRow(`select last_mission_id, last_coop_mission_id from wormix_users_battle_info where user_id = 1`).Scan(&last, &coop)
	}
	heroic := func() (bool, string) {
		_, j := call(t, srv, "POST", "/api/internal/game/get_arena", map[string]any{"ReturnUsersProfiles": false}, h)
		a := j["data"].(map[string]any)
		var ps []string
		for _, p := range a["HeroicProgress"].([]any) {
			ps = append(ps, fmt.Sprint(p.(map[string]any)["DefeatCount"], "/", p.(map[string]any)["WinCount"]))
		}
		return a["SuperBossAvailable"].(bool), fmt.Sprint(ps)
	}

	ms := heroicMissions(heroicDay())
	level := 3
	for i := len(ms) - 1; i >= 0; i-- {
		if ms[i].bossIds[0] == ms[3].bossIds[0] {
			level = i
			break
		}
	}
	first := int(ms[3].bossIds[0])
	// A defeat, then the win: the awards of the difficulty, the solo progress as it was.
	battle(first, 1, -1, true)
	if avail, p := heroic(); !avail || p == "" {
		t.Fatalf("after a defeat: available %v, progress %s", avail, p)
	}
	read()
	before := money
	battle(first, 1, 1, true)
	read()
	avail, p := heroic()
	if avail || last != 31 || money < before+int64(200) {
		t.Fatalf("solo superboss win: available %v, last mission %d, money %d (was %d); progress %s", avail, last, money, before, p)
	}
	want := []string{"0/0", "0/0", "0/0", "0/0"}
	want[level] = "1/1"
	if p != fmt.Sprint(want) {
		t.Fatalf("progress %s, want %v", p, want)
	}
	// The same boss at MEDIUM is the solo boss again (its repeat awards).
	won := money
	battle(first, 0, 1, true)
	read()
	if money <= won {
		t.Fatalf("solo boss repeat: money %d", money)
	}

	// A co-op boss alone: only the 1.61.7 client; the co-op progress moves on.
	if st, _ := battle(101, 0, 1, false); st != 422 {
		t.Fatalf("1.25.0 solo co-op boss: %d, want 422", st)
	}
	if st, _ := battle(102, 0, 1, true); st != 422 {
		t.Fatalf("co-op boss 102 before 101: %d, want 422", st)
	}
	read()
	rubies := real
	if st, j := battle(101, 0, 1, true); st != 200 {
		t.Fatalf("solo co-op boss: %d %v", st, j)
	}
	read()
	if coop != 101 || real <= rubies {
		t.Fatalf("solo co-op boss win: coop %d, real money %d (was %d)", coop, real, rubies)
	}
}
