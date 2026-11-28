package app

import (
	"encoding/json"
	"math/rand/v2"
	"time"

	"github.com/andrij06062003/Wormix/services/api/internal/php"
)

// Superbosses of the 1.61.7 client (its heroic missions): every day four pairs of solo bosses, one for each
// difficulty (Нормально, Гаряче, Саме пекло, Армагеддон), each on its own map. The player fights a pair with a
// friend (or a random partner) on the PvP server, like a co-op boss; the client opens a pair once both of its
// bosses are beaten in the solo campaign. The first win of the day gives the difficulty's awards, and
// superBossAvailable then turns off until the next day (the client shows "completed today"). The day is UTC.

// heroicDifficulties: the solo bosses (bosses161 ids) each difficulty draws its pair from, and its win awards
// (as wormix_missions.awards, one set; 72 is Перевязка, 80 Антитоксин). Only bosses the client can fight in a
// pair: its heroic boss list (§`%2§) has no battle script for 25-27 and 29-31, and a pair with one of them never
// finishes loading.
var heroicDifficulties = []struct {
	bosses []int64
	awards string
}{
	{[]int64{1, 2, 3, 4, 5, 6, 7, 8}, `[{"money":100,"experience":50,"real_money":0,"weapons":[[72,2],[80,2]]}]`},
	{[]int64{6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}, `[{"money":130,"experience":65,"real_money":1,"weapons":[[72,2],[80,2]]}]`},
	{[]int64{12, 13, 14, 15, 16, 17, 18, 19, 20}, `[{"money":160,"experience":80,"real_money":1,"weapons":[[72,3],[80,3]]}]`},
	{[]int64{18, 19, 20, 21, 22, 23, 24, 28}, `[{"money":200,"experience":100,"real_money":2,"weapons":[[72,4],[80,4]]}]`},
}

// heroicMaps: the battle maps of the client's map table (config §=%A§) the pairs are fought on.
var heroicMaps = []int64{1, 3, 4, 5, 6, 8, 14, 26, 33, 34, 36, 40, 43, 46, 53, 58, 61, 72, 84}

type heroicMission struct {
	bossIds []int64
	mapID   int64
}

// heroicDay is today's number (UTC days since 1970).
func heroicDay() int64 { return time.Now().UTC().Unix() / 86400 }

// heroicMissions are the day's pairs, one per difficulty: the same for everyone.
func heroicMissions(day int64) []heroicMission {
	r := rand.New(rand.NewPCG(uint64(day), 0x5e1f_b055))
	out := make([]heroicMission, len(heroicDifficulties))
	for i, d := range heroicDifficulties {
		n := len(d.bosses)
		a := r.IntN(n)
		b := (a + 1 + r.IntN(n-1)) % n
		out[i] = heroicMission{[]int64{d.bosses[a], d.bosses[b]}, heroicMaps[r.IntN(len(heroicMaps))]}
	}
	return out
}

// heroicLevel is the difficulty of today's pair of bosses ids (in any order), -1 when it isn't one.
func heroicLevel(ids []int64) int {
	if len(ids) != 2 {
		return -1
	}
	for i, m := range heroicMissions(heroicDay()) {
		if (ids[0] == m.bossIds[0] && ids[1] == m.bossIds[1]) || (ids[0] == m.bossIds[1] && ids[1] == m.bossIds[0]) {
			return i
		}
	}
	return -1
}

// heroicProgress is wormix_users_battle_info.heroic: the day it is of, whether a pair was won that day (its
// awards given), and the defeats and wins of each difficulty.
type heroicProgress struct {
	Day      int64      `json:"day"`
	Won      bool       `json:"won"`
	Progress [][2]int64 `json:"progress"` // [defeats, wins] by difficulty
}

// heroicOf is the player's progress today (a new day starts it over).
func heroicOf(bi *Model) heroicProgress {
	var h heroicProgress
	if s, ok := bi.Get("heroic").(string); ok {
		_ = json.Unmarshal([]byte(s), &h)
	}
	if day := heroicDay(); h.Day != day {
		h = heroicProgress{Day: day}
	}
	for len(h.Progress) < len(heroicDifficulties) {
		h.Progress = append(h.Progress, [2]int64{})
	}
	return h
}

func setHeroic(bi *Model, h heroicProgress) {
	b, _ := json.Marshal(h)
	bi.Set("heroic", string(b))
}

func heroicAwards(level int) *php.Arr {
	v, _ := php.JSONDecode([]byte(heroicDifficulties[level].awards))
	return v.(*php.Arr)
}

// heroicArena is the superbosses' part of the ArenaResult: whether today's win is still to come, the day's
// pairs, the player's progress in each and the awards of a win.
func heroicArena(bi *Model) []any {
	h := heroicOf(bi)
	missions := php.NewArr()
	progress := php.NewArr()
	awards := php.NewArr()
	for i, m := range heroicMissions(h.Day) {
		missions.Append(php.Assoc("BossIds", php.List(m.bossIds[0], m.bossIds[1]), "MapId", m.mapID))
		progress.Append(php.Assoc("DefeatCount", h.Progress[i][0], "WinCount", h.Progress[i][1]))
		a := idx(heroicAwards(i), 0)
		items := php.NewArr()
		if wa, ok := idx(a, "weapons").(*php.Arr); ok {
			for _, x := range wa.Values() {
				items.Append(php.List(idx(x, 0), idx(x, 1)))
			}
		}
		awards.Append(php.Assoc("Level", int64(i), "Money", idx(a, "money"), "RealMoney", idx(a, "real_money"),
			"Experience", idx(a, "experience"), "Items", items))
	}
	return []any{"SuperBossAvailable", !h.Won, "HeroicMissions", missions, "HeroicProgress", progress, "HeroicAwards", awards}
}

// missionIds is the request's MissionIds: the bosses of a superboss pair (nil when there are fewer than two).
func (c *Ctx) missionIds() []int64 {
	a, ok := c.JSON("MissionIds").(*php.Arr)
	if !ok || a.Len() < 2 {
		return nil
	}
	var ids []int64
	for _, v := range a.Values() {
		ids = append(ids, php.ToInt(v))
	}
	return ids
}

// heroicState: whether the player may fight today's pair ids now (a GetFriendsForBossResult state). A friend
// called to help needs only a battle: the pair being open is checked by the client of who calls.
func heroicState(bi *Model, ids []int64) int {
	if heroicLevel(ids) < 0 {
		return coopNoSuchBoss
	}
	if battlesNow(bi) <= 0 {
		return coopNoBattles
	}
	return coopOK
}

// heroicStartBattle is pvp/start_battle of a superboss pair: takes a battle and records the fight.
func (c *Ctx) heroicStartBattle(ids []int64) Resp {
	uid := c.UserID()
	p := c.findOrFail(defProfile, uid)
	bi := c.findOrFail(defBattleInfo, uid)
	switch heroicState(bi, ids) {
	case coopNoBattles:
		return jsonResp(422, php.Assoc("message", "Not enough battles"))
	case coopLocked:
		return jsonResp(422, php.Assoc("message", "Try to start invalid mission"))
	}
	reagents := c.JSON("Reagents")
	if reagents == nil {
		vals := c.Values(`select "reagent_id" from "wormix_reagents"`)
		reagents = php.List(randomSubset(vals, int(phpRand(0, 3)))...)
	}
	bi.Set("battles_count", battlesNow(bi)-1)
	bi.Set("last_battle_time", time.Now().Unix())
	bi.Set("current_battle_id", c.JSON("BattleId"))
	bi.Set("battle_type", int64(battleTypeCoop))
	bi.Set("mission_id", int64(0))
	bi.Set("awards", php.Assoc("reagents", reagents, "awards", php.NewArr(), "wager", int64(0), "settled", false,
		"items_done", true, "heroic", int64(heroicLevel(ids)), "heroic_day", heroicDay()))
	c.Save(bi)
	return dataResult("UserProfileStructure", c.userProfileStructure(p), "ReagentsForBattle", reagents)
}

// heroicEndBattle settles a superboss fight on the PvP server (coopEndBattle's): see heroicResult; a cancelled
// battle gives the battle back.
func (c *Ctx) heroicEndBattle(bi *Model, awards *php.Arr, result int64) {
	level := int(php.ToInt(awards.Val("heroic")))
	if level < 0 || level >= len(heroicDifficulties) {
		return
	}
	if result == 0 {
		bi.Set("battles_count", php.ToInt(bi.Get("battles_count"))+1)
		return
	}
	reagents, _ := awards.Val("reagents").(*php.Arr)
	c.heroicResult(bi, level, php.ToInt(awards.Val("heroic_day")), result, reagents, nil, nil)
}

// heroicResult counts a superboss fight of difficulty level started on day: a win counts and, the first of
// the day, gives the difficulty's awards and reagents (nil: none); a defeat (-1) counts. p and w are the
// player's profile and worm (nil: loaded here).
func (c *Ctx) heroicResult(bi *Model, level int, day, result int64, reagents *php.Arr, p, w *Model) {
	h := heroicOf(bi)
	sameDay := day == h.Day
	switch result {
	case 1:
		if sameDay {
			h.Progress[level][1]++
		}
		if !h.Won {
			h.Won = true
			bi.Set("last_boss_fight_time", time.Now().Unix())
			if p == nil {
				p = must(c.First(defProfile, `where "user_id" = ?`, bi.Get("user_id")))
			}
			if w == nil {
				w = must(c.First(defWorm, `where "owner_id" = ?`, bi.Get("user_id")))
			}
			if reagents != nil {
				c.addReagents(p, reagents)
			}
			c.giveAwards(heroicAwards(level), false, p, w)
		}
	case -1:
		if sameDay {
			h.Progress[level][0]++
		}
	}
	setHeroic(bi, h)
}

// Solo superbosses: the 1.61.7 client's own local battle against both bosses of a pair (§9#@§.§7"+§, which
// the patched client starts from the pair's "random partner" button) sends the main server's StartBattle with
// the pair's first boss and EndBattle with Type 1 (the patch sets the battle's difficulty to HARD; a solo boss
// is fought at MEDIUM, 0).

// heroicSoloLevel is the difficulty of the solo superboss fight bi records (-1 when it isn't one): a 1.61.7
// solo boss battle (battle_type 1) ended with Type 1 whose boss is the first of one of today's pairs (the
// hardest one when two pairs start with it).
func (c *Ctx) heroicSoloLevel(bi *Model) int {
	if !c.client161() || php.ToInt(bi.Get("battle_type")) != 1 || php.ToInt(c.JSON("Type")) != 1 {
		return -1
	}
	mid := php.ToInt(bi.Get("mission_id"))
	ms := heroicMissions(heroicDay())
	for i := len(ms) - 1; i >= 0; i-- {
		if ms[i].bossIds[0] == mid {
			return i
		}
	}
	return -1
}
