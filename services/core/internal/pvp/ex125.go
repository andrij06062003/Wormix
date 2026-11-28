package pvp

import (
	"math/rand/v2"
	"slices"
	"sync"
	"time"

	"github.com/andrij06062003/Wormix/services/core/internal/proto"
	"github.com/andrij06062003/Wormix/services/core/internal/wire"
)

// 1.25.0 PvP (the client's "ex" protocol). The 1.25.0 client finds its battle on the PvP connection itself,
// not on the main server:
//   - Friend duel: the caller sends CreateBattleRequest (FRIEND_PVP) and gets CallToBattle; the friend gets
//     CallToBattle on the main connection, connects to the PvP server and answers JoinToBattle or
//     RejectBattleOffer. When everyone has joined, all get BattleCreated.
//   - Wager battle: CreateBattleRequest (WAGER_*) queues the player per wager; when enough players wait, all
//     get BattleCreated.
//
// After BattleCreated every client loads the map and sends ReadyForBattle; when all are ready each gets
// StartBattle (with its player number) and the battle runs on the same connection as a 1.05.0 one (Battle,
// with v125 set). Until then either side can CancelBattle; a failure is BattleCreationFailure.
//
// Player numbers are places in the battle's player list (from 0), which is also the turn order.

const (
	// client -> server
	cmdExCreateBattle = 1001 // 1.05.0's BattleLogin has the same id: this one is signed
	cmdExJoin         = 1002
	cmdExReject       = 1003
	cmdExCancel       = 1004
	cmdExWidenSearch  = 1008
	cmdExReady        = 1023

	// server -> client
	cmdExStartBattle     = 2001
	cmdExCallToBattle    = 2002 // also on the main connection, to the friend
	cmdExCreationFailure = 2003
	cmdExBattleCreated   = 2006
)

// PvpBattleType.
const (
	exPveFriend      = 1
	exPvePartner     = 2
	exFriendPvp      = 3
	exWagerDuel      = 4
	exWager4ForAll   = 5
	exWager2x2       = 6
	exWager2x2Friend = 7
	exWager3ForAll   = 8
)

// CallToBattleResultType: the reason of a BattleCreationFailure.
const (
	exServerError  = 0
	exRejected     = 2
	exOffline      = 3
	exBusy         = 4
	exCanceled     = 6
	exTimeout      = 7
	exClientError  = 8
	exDisconnected = 9
	exNoMoney      = 10
)

// sysPlayerJoined: the PvpSystemMessage the caller gets when the friend has joined.
const sysPlayerJoined = 11

// exReadyTimeout: how long the players get to load the map (the client gives up after 30 s).
var exReadyTimeout = 25 * time.Second

// exWager is a wager of the 1.25.0 client (by its id): the money each player puts in, the battle type and
// how many players it takes.
type exWager struct {
	value   int32
	typ     int
	players int

	// 1.61.7: what a win pays on top of the wager given back (award), and, for a wager whose value grows with
	// the team (the ranked duel), the value and award by the number of worms (values, awards).
	award          int32
	values, awards []int32
}

// stake is the wager and award of a player with a team of units worms.
func (wg exWager) stake(units int) (value, award int32) {
	if len(wg.values) == 0 {
		return wg.value, wg.award
	}
	i := min(max(units, 1), len(wg.values)) - 1
	return wg.values[i], wg.awards[i]
}

// exWagers161 are the wagers of the 1.61.7 client's table that are a random battle (the others are co-op
// bosses and friend battles, exWagerType161): its value, award, battle type and how many players it takes.
var exWagers161 = map[int16]exWager{
	1: {typ: exWagerDuel, players: 2, values: []int32{5, 10, 20, 30}, awards: []int32{5, 10, 20, 30}},
	3: {value: 300, award: 250, typ: exWagerDuel, players: 2},
	4: {value: 60, award: 50, typ: exWager2x2, players: 4},
	5: {value: 70, award: 120, typ: exWager3ForAll, players: 3},
	6: {value: 20, award: 15, typ: exWagerDuel, players: 2},
	7: {value: 60, award: 50, typ: exWager2x2, players: 4},
	8: {typ: exWagerDuel, players: 2},
}

var exWagers = map[int]exWager{
	1: {value: 15, typ: exWagerDuel, players: 2},
	2: {value: 50, typ: exWagerDuel, players: 2},
	3: {value: 300, typ: exWagerDuel, players: 2},
	4: {value: 50, typ: exWager2x2, players: 4},
	5: {value: 50, typ: exWager3ForAll, players: 3},
	6: {value: 50, typ: exWager4ForAll, players: 4},
	7: {value: 50, typ: exWager2x2, players: 4},
}

type exMember struct {
	userID uint32
	team   int
	names  string // JSON {worm id: name}, as the client sent it
	social byte
	main   Player
	conn   Conn // its PvP connection, once it is in the room
	ready  bool
}

// Stages of a room.
const (
	exInviting = iota // waiting for the friend to join
	exStarting        // taking the wagers in the API
	exLoading         // BattleCreated sent, waiting for ReadyForBattle
)

// exRoom is a battle being set up.
type exRoom struct {
	id                       uint32
	typ                      int
	wagerID                  int
	wager                    int32
	award                    int32 // 1.61.7: what a win pays on top of the wager
	mapID                    uint32
	missions                 []int16
	randomWeapons, randomMap bool
	members                  []*exMember // in player-number order
	stage                    int
	since                    time.Time // start of the stage

	// v161: a battle of 1.61.7 clients (co-op boss or friend battle): its messages have the 1.61.7 layout, with
	// the client's wager id (wager161) and the params JSON it sent, given back as it is.
	v161     bool
	wager161 int16
	params   string
}

type exTicket struct {
	m     *exMember
	key   exQueueKey
	mapID uint32
}

// exQueueKey: who can fight whom. The 1.25.0 and 1.61.7 games can't play together and number their wagers
// apart; a wager whose value grows with the team only matches teams of one size (each puts in the same).
type exQueueKey struct {
	v161    bool
	wagerID int
	units   int

	missions string // a co-op boss with a random partner: its missions (exMissionsKey)
}

var (
	exMu    sync.Mutex
	exRooms = map[uint32]*exRoom{}
	exQueue []*exTicket // in arrival order
)

func (r *exRoom) member(userID uint32) *exMember {
	for _, m := range r.members {
		if m.userID == userID {
			return m
		}
	}
	return nil
}

func (r *exRoom) memberOf(c Conn) *exMember {
	for _, m := range r.members {
		if m.conn != nil && m.conn == c {
			return m
		}
	}
	return nil
}

// is125 reports whether a main-server player uses the 1.25.0 client.
func is125(p Player) bool {
	v, ok := p.(interface{ V125() bool })
	return ok && v.V125()
}

// is161 reports whether a main-server player uses the 1.61.7 client (is125 is true for it too).
func is161(p Player) bool {
	v, ok := p.(interface{ V161() bool })
	return ok && v.V161()
}

func message125(cmd uint32, secure bool, body func(w *wire.Writer)) []byte {
	var w wire.Writer
	body(&w)
	return proto.Frame125(cmd, w.B, secure)
}

func exFailure(battleID, refuserID uint32, social byte, reason int) []byte {
	return message125(cmdExCreationFailure, false, func(w *wire.Writer) {
		w.U32(battleID)
		w.U32(refuserID)
		w.U8(social)
		w.I16(reason)
	})
}

func sendLoginError125(c Conn, code int) {
	c.SendMessage(message125(CmdLoginError, false, func(w *wire.Writer) { w.I16(code) }))
}

func readI16s(r *wire.Reader) []int16 {
	n := int(r.U16())
	out := make([]int16, 0, n)
	for i := 0; i < n; i++ {
		out = append(out, int16(r.U16()))
	}
	return out
}

func writeI16s(w *wire.Writer, l []int16) {
	w.U16(uint16(len(l)))
	for _, x := range l {
		w.I16(int(x))
	}
}

// exLogin is the player part that starts CreateBattleRequest, JoinToBattle and RejectBattleOffer.
type exLogin struct {
	id      uint32
	authKey string
	names   string
	social  byte
}

func readExLogin(r *wire.Reader) exLogin {
	var l exLogin
	l.id = r.U32()
	r.UTF() // profileSocialId
	l.social = r.U8()
	l.authKey = r.UTF()
	l.names = r.UTF()
	r.U16() // mainServerId
	return l
}

// exAuth: the player must be logged in to the main server with the same key, from the 1.25.0 client.
func exAuth(c Conn, l exLogin) Player {
	main := Find(l.id)
	if main == nil || l.authKey == "" || main.AuthKey() != l.authKey || !is125(main) {
		logf("[PvP] 1.25.0 login of %d refused: not logged in to the main server with this key", l.id)
		sendLoginError125(c, loginErrIncorrectKey)
		return nil
	}
	return main
}

// handleEx handles the 1.25.0 lobby commands of a PvP connection. Returns false for anything else.
func handleEx(c Conn, cmd uint32, body []byte) bool {
	switch cmd {
	case cmdExCreateBattle:
		switch {
		case wire.IsSecureWith(body, wire.SecretKey161):
			markV161(c)
			exCreate161(c, body)
		case wire.IsSecureWith(body, wire.SecretKey125):
			exCreate(c, body)
		default:
			return false // 1.05.0 BattleLogin
		}
	case cmdExJoin:
		if wire.IsSecureWith(body, wire.SecretKey161) {
			markV161(c)
		}
		exJoin(c, body)
	case cmdExReject:
		if wire.IsSecureWith(body, wire.SecretKey161) {
			markV161(c)
		}
		exReject(c, body)
	case cmdExCancel:
		exCancel(c, exCanceled)
	case cmdExWidenSearch:
		// Any player of the same wager is taken anyway.
	case cmdExReady:
		exReady(c, wire.NewReader(body).U32())
	default:
		return false
	}
	return true
}

// ---- CreateBattleRequest -----------------------------------------------------------------------------------

func exCreate(c Conn, body []byte) {
	r := wire.NewReader(body)
	l := readExLogin(r)
	typ := int(int16(r.U16()))
	mapID := r.U32()
	wagerIDs := readI16s(r)
	missions := readI16s(r)
	ids := make([]uint32, r.U16())
	for i := range ids {
		ids[i] = r.U32()
	}
	teams := make([]int, r.U16())
	for i := range teams {
		teams[i] = int(r.U8())
	}
	randomWeapons := r.Bool()
	randomMap := r.Bool()

	main := exAuth(c, l)
	if main == nil {
		return
	}
	me := &exMember{userID: l.id, names: l.names, social: l.social, main: main, conn: c}
	switch typ {
	case exFriendPvp, exPveFriend:
		if typ == exPveFriend && len(missions) == 0 {
			c.SendMessage(exFailure(0, l.id, l.social, exClientError))
			return
		}
		room := &exRoom{typ: typ, mapID: mapID, missions: missions, randomWeapons: randomWeapons, randomMap: randomMap}
		exInvite(me, room, ids, teams)
	case exWagerDuel, exWager2x2, exWager3ForAll, exWager4ForAll:
		if len(wagerIDs) == 0 {
			c.SendMessage(exFailure(0, l.id, l.social, exClientError))
			return
		}
		wg, ok := exWagers[int(wagerIDs[0])]
		if !ok {
			c.SendMessage(exFailure(0, l.id, l.social, exClientError))
			return
		}
		exEnqueue(me, int(wagerIDs[0]), wg, mapID, false)
	default:
		logf("[PvP] %d asked for a 1.25.0 battle of type %d: not supported yet", l.id, typ)
		c.SendMessage(exFailure(0, l.id, l.social, exServerError))
	}
}

// markV161 marks a PvP connection as a 1.61.7 client's (what it gets is signed with the 1.61.7 salt).
func markV161(c Conn) {
	if s, ok := c.(interface{ SetV161() }); ok {
		s.SetV161()
	}
}

// wagerPvePartner161 is the 1.61.7 client's wager of a co-op boss (a superboss pair) with a random partner.
const wagerPvePartner161 = 14

// exWagerType161 is the battle type of a 1.61.7 wager id (PvpBattleType of the client's wager table): the co-op
// bosses (12; 16 and 18 are its rope race and the other bosses' variant) and the friend battles (15, 17).
func exWagerType161(wager int16) int {
	switch wager {
	case 12, 16, 18:
		return exPveFriend
	case 15, 17:
		return exFriendPvp
	}
	return 0
}

// exCreate161 is the 1.61.7 CreateBattleRequest: the 1.25.0 one with one wager id instead of the battle type
// and wager ids, and a params JSON and the friend's social network instead of the random flags. The co-op
// bosses, friend battles, random wager battles (exWagers161, the player alone) and a superboss pair with a
// random partner (wagerPvePartner161) are supported; not yet the mercenaries' duel or a 2x2 with a friend.
func exCreate161(c Conn, body []byte) {
	r := wire.NewReader(body)
	l := readExLogin(r)
	mapID := r.U32()
	wager := int16(r.U16())
	missions := readI16s(r)
	ids := make([]uint32, r.U16())
	for i := range ids {
		ids[i] = r.U32()
	}
	teams := make([]int, r.U16())
	for i := range teams {
		teams[i] = int(r.U8())
	}
	params := r.UTF()

	main := exAuth(c, l)
	if main == nil {
		return
	}
	me := &exMember{userID: l.id, names: l.names, social: l.social, main: main, conn: c}
	typ := exWagerType161(wager)
	switch {
	case typ == exPveFriend && len(missions) == 0:
		c.SendMessage(exFailure(0, l.id, l.social, exClientError))
	case typ != 0:
		room := &exRoom{typ: typ, mapID: mapID, missions: missions, v161: true, wager161: wager, params: params}
		exInvite(me, room, ids, teams)
	case exWagers161[wager].players > 0 && len(ids) <= 1:
		exEnqueue(me, int(wager), exWagers161[wager], mapID, true)
	case wager == wagerPvePartner161 && len(missions) > 0:
		exEnqueuePartner(me, wager, missions, mapID)
	default:
		logf("[PvP] %d asked for a 1.61.7 battle of wager %d: not supported yet", l.id, wager)
		c.SendMessage(exFailure(0, l.id, l.social, exServerError))
	}
}

// exLeaveLocked takes the player out of the queue and out of the rooms it is in (a stale request of its own).
func exLeaveLocked(userID uint32) {
	exQueue = slices.DeleteFunc(exQueue, func(t *exTicket) bool { return t.m.userID == userID })
	for _, room := range exRooms {
		if m := room.member(userID); m != nil {
			exCancelRoomLocked(room, m, exCanceled)
		}
	}
}

// exBusyLocked: in a room, in the queue or in a battle.
func exBusyLocked(userID uint32) bool {
	for _, room := range exRooms {
		if room.member(userID) != nil {
			return true
		}
	}
	for _, t := range exQueue {
		if t.m.userID == userID {
			return true
		}
	}
	return isInBattle(userID)
}

// exCancelRoomLocked ends a room that won't become a battle: the others in it get BattleCreationFailure with
// the reason, and wagers already taken are given back.
func exCancelRoomLocked(room *exRoom, by *exMember, reason int) {
	if exRooms[room.id] != room {
		return
	}
	delete(exRooms, room.id)
	logf("[PvP %d] cancelled by %d (reason %d)", room.id, by.userID, reason)
	msg := exFailure(room.id, by.userID, by.social, reason)
	for _, m := range room.members {
		if m != by && m.conn != nil {
			m.conn.SendMessage(msg)
		}
	}
	if room.stage == exLoading {
		exRefund(room)
	}
	// exStarting: exStart sees the room gone and gives the wagers back itself.
}

func exRefund(room *exRoom) {
	type refund struct {
		token  string
		userID uint32
	}
	var todo []refund
	for _, m := range room.members {
		todo = append(todo, refund{m.main.Token(), m.userID})
	}
	go func() {
		for _, r := range todo {
			tryEndBattle(r.token, r.userID, room.id, 0)
		}
	}()
}

// ---- Friend duel -------------------------------------------------------------------------------------------

func exInvite(me *exMember, room *exRoom, ids []uint32, teams []int) {
	friend := &exMember{names: "{}", team: 1}
	for i, id := range ids {
		team := 0
		if i < len(teams) {
			team = teams[i]
		}
		if id == me.userID {
			me.team = team
		} else if friend.userID == 0 {
			friend.userID, friend.team = id, team
		}
	}
	if room.typ == exPveFriend {
		me.team, friend.team = 0, 0 // both against the boss
	}
	if friend.userID == 0 || (friend.team == me.team && room.typ != exPveFriend) {
		me.conn.SendMessage(exFailure(0, friend.userID, 0, exClientError))
		return
	}
	friend.main = Find(friend.userID)
	if friend.main == nil || !is125(friend.main) || is161(friend.main) != room.v161 {
		me.conn.SendMessage(exFailure(0, friend.userID, 0, exOffline))
		return
	}

	exMu.Lock()
	exLeaveLocked(me.userID)
	if exBusyLocked(friend.userID) {
		exMu.Unlock()
		me.conn.SendMessage(exFailure(0, friend.userID, 0, exBusy))
		return
	}
	room.id = newBattleID()
	room.members = []*exMember{me, friend}
	room.stage, room.since = exInviting, time.Now()
	exRooms[room.id] = room
	exMu.Unlock()
	logf("[PvP %d] %d calls %d to a battle", room.id, me.userID, friend.userID)

	profiles, err := exProfiles(room)
	exMu.Lock()
	defer exMu.Unlock()
	if exRooms[room.id] != room {
		return // cancelled meanwhile
	}
	if err != nil {
		logf("[PvP %d] can't load the profiles: %v", room.id, err)
		exCancelRoomLocked(room, friend, exServerError) // tells the caller
		return
	}
	call := message125(cmdExCallToBattle, false, func(w *wire.Writer) {
		w.U32(me.userID)
		if room.v161 {
			w.I16(int(room.wager161))
		} else {
			w.I16(room.typ)
		}
		w.U32(room.id)
		w.U32(room.mapID)
		writeI16s(w, room.missions)
		exWriteProfiles(w, room, profiles)
		if room.v161 {
			w.UTF(room.params)
			return
		}
		w.Bool(room.randomWeapons)
		w.Bool(room.randomMap)
	})
	me.conn.SendMessage(call)
	friend.main.SendMessage(call)
}

func exProfiles(room *exRoom) ([]proto.UserProfile, error) {
	out := make([]proto.UserProfile, len(room.members))
	for i, m := range room.members {
		p, err := getProfile(m.main.Token())
		if err != nil {
			return nil, err
		}
		out[i] = p
	}
	return out, nil
}

func exWriteProfiles(w *wire.Writer, room *exRoom, profiles []proto.UserProfile) {
	w.U16(uint16(len(room.members)))
	for i, m := range room.members {
		if room.v161 {
			proto.WritePvpProfile161(w, &profiles[i], m.names, byte(i), byte(m.team))
		} else {
			proto.WritePvpProfile125(w, &profiles[i], m.names, m.social, byte(i), byte(m.team))
		}
	}
}

func exJoin(c Conn, body []byte) {
	r := wire.NewReader(body)
	l := readExLogin(r)
	battleID := r.U32()
	main := exAuth(c, l)
	if main == nil {
		return
	}
	exMu.Lock()
	room := exRooms[battleID]
	var m *exMember
	if room != nil {
		m = room.member(l.id)
	}
	if m == nil || room.stage != exInviting || m.conn != nil {
		exMu.Unlock()
		c.SendMessage(exFailure(battleID, l.id, l.social, exCanceled))
		return
	}
	m.conn, m.main, m.names, m.social = c, main, l.names, l.social
	logf("[PvP %d] %d joined", room.id, l.id)
	joined := message125(CmdSystemMessage, false, func(w *wire.Writer) {
		w.I16(sysPlayerJoined)
		w.U8(byte(slices.Index(room.members, m)))
	})
	all := true
	for _, x := range room.members {
		if x.conn == nil {
			all = false
		} else if x != m {
			x.conn.SendMessage(joined)
		}
	}
	if all {
		room.stage, room.since = exStarting, time.Now()
	}
	exMu.Unlock()
	if all {
		exStart(room)
	}
}

func exReject(c Conn, body []byte) {
	r := wire.NewReader(body)
	l := readExLogin(r)
	battleID := r.U32()
	manual := r.Bool()
	if exAuth(c, l) == nil {
		return
	}
	exMu.Lock()
	defer exMu.Unlock()
	room := exRooms[battleID]
	if room == nil || room.stage != exInviting {
		return
	}
	m := room.member(l.id)
	if m == nil {
		return
	}
	m.social = l.social
	reason := exRejected
	if !manual {
		reason = exBusy // the client said no by itself: its player is busy
	}
	exCancelRoomLocked(room, m, reason)
}

// exCancel: the player gave up (CancelBattle) or its connection closed.
func exCancel(c Conn, reason int) {
	exMu.Lock()
	defer exMu.Unlock()
	exQueue = slices.DeleteFunc(exQueue, func(t *exTicket) bool { return t.m.conn == c })
	for _, room := range exRooms {
		if m := room.memberOf(c); m != nil {
			exCancelRoomLocked(room, m, reason)
		}
	}
}

// ---- Wager battles -----------------------------------------------------------------------------------------

// exEnqueue queues the player for a battle of the wager; when enough players of it wait, the battle starts.
func exEnqueue(me *exMember, wagerID int, wg exWager, mapID uint32, v161 bool) {
	fail := func(reason int) { me.conn.SendMessage(exFailure(0, me.userID, me.social, reason)) }
	profile, err := getProfile(me.main.Token())
	if err != nil {
		logf("[PvP] can't load profile of %d: %v", me.userID, err)
		fail(exServerError)
		return
	}
	key := exQueueKey{v161: v161, wagerID: wagerID}
	if len(wg.values) > 0 {
		key.units = len(profile.WormsGroup)
	}
	value, award := wg.stake(key.units)
	if int64(profile.Money) < int64(value) {
		fail(exNoMoney)
		return
	}

	exMu.Lock()
	exLeaveLocked(me.userID)
	if isInBattle(me.userID) {
		exMu.Unlock()
		fail(exBusy)
		return
	}
	exQueue = append(exQueue, &exTicket{m: me, key: key, mapID: mapID})
	var group []*exTicket
	for _, t := range exQueue {
		if t.key == key {
			group = append(group, t)
			if len(group) == wg.players {
				break
			}
		}
	}
	if len(group) < wg.players {
		exMu.Unlock()
		logf("[PvP] %d waits for a battle of wager %d (%d of %d)", me.userID, wagerID, len(group), wg.players)
		return
	}
	exQueue = slices.DeleteFunc(exQueue, func(t *exTicket) bool { return slices.Contains(group, t) })
	// The map is the one of who waited longest; the turn order is random.
	room := &exRoom{id: newBattleID(), typ: wg.typ, wagerID: wagerID, wager: value, award: award, mapID: group[0].mapID,
		missions: []int16{}, randomMap: true, stage: exStarting, since: time.Now(), v161: v161, wager161: int16(wagerID)}
	for _, t := range group {
		room.members = append(room.members, t.m)
	}
	rand.Shuffle(len(room.members), func(i, j int) { room.members[i], room.members[j] = room.members[j], room.members[i] })
	for i, m := range room.members {
		m.team = i // each for himself
		if wg.typ == exWager2x2 {
			m.team = i % 2 // turns alternate between the teams
		}
	}
	exRooms[room.id] = room
	exMu.Unlock()
	exStart(room)
}

// exMissionsKey is the missions as a queue key: who asks for the same bosses fight them together.
func exMissionsKey(missions []int16) string {
	b := make([]byte, 0, 2*len(missions))
	for _, m := range missions {
		b = append(b, byte(uint16(m)>>8), byte(m))
	}
	return string(b)
}

// exEnqueuePartner queues the player for a co-op boss (a 1.61.7 superboss pair) with a random partner: the
// first other player who asks for the same bosses fights them with it, on the map of who waited longer.
func exEnqueuePartner(me *exMember, wager int16, missions []int16, mapID uint32) {
	key := exQueueKey{v161: true, wagerID: int(wager), missions: exMissionsKey(missions)}
	exMu.Lock()
	exLeaveLocked(me.userID)
	if isInBattle(me.userID) {
		exMu.Unlock()
		me.conn.SendMessage(exFailure(0, me.userID, me.social, exBusy))
		return
	}
	i := slices.IndexFunc(exQueue, func(t *exTicket) bool { return t.key == key })
	if i < 0 {
		exQueue = append(exQueue, &exTicket{m: me, key: key, mapID: mapID})
		exMu.Unlock()
		logf("[PvP] %d waits for a partner for the bosses %v", me.userID, missions)
		return
	}
	other := exQueue[i]
	exQueue = slices.Delete(exQueue, i, i+1)
	// Both on team 0, against the bosses.
	room := &exRoom{id: newBattleID(), typ: exPvePartner, mapID: other.mapID, missions: missions,
		members: []*exMember{other.m, me}, stage: exStarting, since: time.Now(), v161: true, wager161: wager}
	exRooms[room.id] = room
	exMu.Unlock()
	exStart(room)
}

// ---- Start -------------------------------------------------------------------------------------------------

// exStart records the battle in the API for everyone (taking the wagers, or a battle for a co-op boss) and
// sends BattleCreated.
func exStart(room *exRoom) {
	profiles := make([]proto.UserProfile, len(room.members))
	var reagents []int32 // the first player's, for everyone
	coop := room.typ == exPveFriend || room.typ == exPvePartner
	for i, m := range room.members {
		give := reagents
		if room.wager == 0 && !coop {
			give = []int32{}
		}
		var p proto.UserProfile
		var got []int32
		var err error
		if coop {
			p, got, err = startCoopBattle(m.main.Token(), room.id, room.missions, give)
		} else {
			p, got, err = startAwardBattle(m.main.Token(), room.id, room.wager, room.award, give)
		}
		if err != nil {
			logf("[PvP %d] can't start the battle for %d: %v", room.id, m.userID, err)
			for _, x := range room.members[:i] {
				tryEndBattle(x.main.Token(), x.userID, room.id, 0)
			}
			reason := exServerError
			if isNotEnoughMoney(err) && !coop {
				reason = exNoMoney
			}
			exMu.Lock()
			if exRooms[room.id] == room {
				delete(exRooms, room.id)
				msg := exFailure(room.id, m.userID, m.social, reason)
				for _, x := range room.members {
					if x.conn != nil {
						x.conn.SendMessage(msg)
					}
				}
			}
			exMu.Unlock()
			return
		}
		if i == 0 {
			reagents = got
		}
		profiles[i] = p
	}

	exMu.Lock()
	defer exMu.Unlock()
	if exRooms[room.id] != room {
		logf("[PvP %d] cancelled before it started", room.id)
		exRefund(room)
		return
	}
	room.stage, room.since = exLoading, time.Now()
	msg := message125(cmdExBattleCreated, true, func(w *wire.Writer) {
		w.I16(room.typ)
		w.U32(room.id)
		if room.v161 {
			w.I16(int(room.wager161))
		} else {
			w.I16(room.wagerID)
		}
		w.U32(room.mapID)
		writeI16s(w, room.missions)
		exWriteProfiles(w, room, profiles)
		w.I32(int32(rand.IntN(1000)))
		w.U16(uint16(len(reagents)))
		for _, x := range reagents {
			w.U8(byte(x))
		}
		if room.v161 {
			w.I16(0) // questId
			// The rating and rank points of a win, a defeat and a draw (none here), each after a short.
			w.I16(0)
			for range 3 {
				w.I16(0)
				w.I32(0)
				w.I32(0)
			}
			w.I32(int32(time.Now().Unix())) // serverTime
		}
	})
	ids := make([]uint32, len(room.members))
	for i, m := range room.members {
		ids[i] = m.userID
		m.conn.SendMessage(msg)
	}
	logf("[PvP %d] created: type %d, wager %d, players %s", room.id, room.typ, room.wager, joinIDs(ids))
}

func exReady(c Conn, battleID uint32) {
	exMu.Lock()
	defer exMu.Unlock()
	room := exRooms[battleID]
	if room == nil || room.stage != exLoading {
		return
	}
	m := room.memberOf(c)
	if m == nil {
		return
	}
	m.ready = true
	for _, x := range room.members {
		if !x.ready {
			return
		}
	}
	exLaunchLocked(room)
}

// exLaunchLocked turns the room into a battle and starts it for the players who are ready (one who isn't
// loses when it doesn't show up).
func exLaunchLocked(room *exRoom) {
	delete(exRooms, room.id)
	players := make([]*player, len(room.members))
	for i, m := range room.members {
		players[i] = &player{userID: m.userID, team: m.team, token: m.main.Token()}
	}
	b := newBattle(room.id, room.wager, players, players)
	b.v125 = true
	b.v161 = room.v161
	b.pve = room.typ == exPveFriend || room.typ == exPvePartner
	addBattle(b)
	for _, m := range room.members {
		if m.ready {
			b.Login(m.conn, m.userID)
		}
	}
}

// exTick expires invitations nobody answered and rooms whose players don't finish loading.
func exTick() {
	exMu.Lock()
	defer exMu.Unlock()
	now := time.Now()
	for _, room := range exRooms {
		switch room.stage {
		case exInviting:
			if now.Sub(room.since) > ChallengeTimeout {
				for _, m := range room.members {
					if m.conn == nil {
						exCancelRoomLocked(room, m, exTimeout)
						break
					}
				}
			}
		case exLoading:
			if now.Sub(room.since) > exReadyTimeout {
				if slices.ContainsFunc(room.members, func(m *exMember) bool { return m.ready }) {
					exLaunchLocked(room)
				} else {
					exCancelRoomLocked(room, room.members[0], exTimeout)
				}
			}
		}
	}
}
