package pvp

import (
	"errors"
	"net/http"

	"github.com/andrij06062003/Wormix/services/core/internal/api"
	"github.com/andrij06062003/Wormix/services/core/internal/csx"
	"github.com/andrij06062003/Wormix/services/core/internal/jsonx"
	"github.com/andrij06062003/Wormix/services/core/internal/proto"
)

// Calls to wormix-api's /api/internal/pvp/ routes. Each call acts as one player: the API checks the player's
// session key in X-SESSION-KEY.

// catchErr runs f, turning a panic (a C# exception) into an error.
func catchErr(f func()) error {
	if exc := csx.Catch(f); exc != nil {
		return exc
	}
	return nil
}

// getProfile is PvpApi.GetProfile: the player's own profile.
func getProfile(token string) (p proto.UserProfile, err error) {
	obj, err := api.PostPvP("pvp/profile", token, []byte("{}"))
	if err != nil {
		return p, err
	}
	err = catchErr(func() {
		data := obj.Get("data")
		if data == nil {
			csx.NullRef("data")
		}
		p = proto.DecodeUserProfile(data)
	})
	return p, err
}

// startBattle is PvpApi.StartBattle: records the battle for the player and takes the wager. Pass the reagents
// the first player got to the second player (nil makes the API choose them).
func startBattle(token string, battleID uint32, wager int32, reagents []int32) (p proto.UserProfile, got []int32, err error) {
	return postStartBattle(token, jsonx.NewObject().Int("BattleId", int64(battleID)).Int("Wager", int64(wager)), reagents)
}

// startAwardBattle is startBattle with the award a win pays on top of the wager given back (the 1.61.7
// wagers'; 0 leaves it to the API).
func startAwardBattle(token string, battleID uint32, wager, award int32, reagents []int32) (p proto.UserProfile, got []int32, err error) {
	body := jsonx.NewObject().Int("BattleId", int64(battleID)).Int("Wager", int64(wager))
	if award > 0 {
		body.Int("Award", int64(award))
	}
	return postStartBattle(token, body, reagents)
}

// startCoopBattle is startBattle for a co-op boss fight (mission 101+ of the 1.25.0 client, or a 1.61.7
// superboss pair: two missions): the API takes a battle instead of a wager and pays the boss's awards out at
// endBattle. A 422 is a player who has no battles left or for whom the boss isn't open.
func startCoopBattle(token string, battleID uint32, missions []int16, reagents []int32) (p proto.UserProfile, got []int32, err error) {
	return postStartBattle(token, withMissions(jsonx.NewObject().Int("BattleId", int64(battleID)).Int("Wager", 0), missions), reagents)
}

// withMissions adds the co-op boss to an API request: MissionId, the first mission, and for a superboss pair
// MissionIds, all of them.
func withMissions(o *jsonx.ObjectWriter, missions []int16) *jsonx.ObjectWriter {
	o.Int("MissionId", int64(missions[0]))
	if len(missions) > 1 {
		ids := make([]int64, len(missions))
		for i, m := range missions {
			ids[i] = int64(m)
		}
		o.Ints("MissionIds", ids)
	}
	return o
}

func postStartBattle(token string, body *jsonx.ObjectWriter, reagents []int32) (p proto.UserProfile, got []int32, err error) {
	if reagents == nil {
		body.Ints("Reagents", nil)
	} else {
		r := make([]int64, len(reagents))
		for i, x := range reagents {
			r[i] = int64(x)
		}
		body.Ints("Reagents", r)
	}
	obj, err := api.PostPvP("pvp/start_battle", token, body.Bytes())
	if err != nil {
		return p, nil, err
	}
	err = catchErr(func() {
		data := obj.Get("data")
		if data == nil {
			csx.NullRef("data")
		}
		if data.Kind != jsonx.Object {
			csx.Throw(csx.Generic, "Cannot access child value on %v", data.Kind)
		}
		ups := data.Obj.Get("UserProfileStructure")
		if ups == nil {
			csx.NullRef("UserProfileStructure")
		}
		p = proto.DecodeUserProfile(ups)
		got = []int32{}
		if r := data.Obj.Get("ReagentsForBattle"); r != nil {
			if l := proto.DecodeInts(r); l != nil {
				got = l
			}
		}
	})
	return p, got, err
}

// endBattle is PvpApi.EndBattle: pays out the result the PvP server decided: 1 win, 0 draw/cancelled, -1 loss.
func endBattle(token string, battleID uint32, result int) error {
	_, err := api.PostPvP("pvp/end_battle", token, jsonx.NewObject().Int("BattleId", int64(battleID)).Int("Result", int64(result)).Bytes())
	return err
}

// tryEndBattle is endBattle for when nobody waits for the answer: errors are only logged.
func tryEndBattle(token string, userID, battleID uint32, result int) {
	if err := endBattle(token, battleID, result); err != nil {
		logf("[PvP] can't record result %d of battle %d for %d: %v", result, battleID, userID, err)
	}
}

// isNotEnoughMoney: the API answers 422 when the player can't afford the wager.
func isNotEnoughMoney(err error) bool {
	var se *api.StatusError
	return errors.As(err, &se) && se.Status == http.StatusUnprocessableEntity
}
