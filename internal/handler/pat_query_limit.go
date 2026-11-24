package handler

import (
	"sync"

	"auto-dba/internal/store"
)

// patQuerySlots 只统计 PAT 正在连库执行的查询。浏览器查询不进入这里。
type patQuerySlots struct {
	mu    sync.Mutex
	users map[string]int
	insts map[string]int
}

var patSlots = &patQuerySlots{
	users: map[string]int{},
	insts: map[string]int{},
}

// acquirePATQuery 占用该用户和实例的一个在途名额。用户配额高于实例默认上限时，不再被实例默认卡住。
func acquirePATQuery(userID, instanceID string, userLimit int) (release func(), ok bool) {
	if userLimit < 1 {
		userLimit = store.DefaultPATQueryConcurrency
	}
	patSlots.mu.Lock()
	defer patSlots.mu.Unlock()
	if patSlots.users[userID] >= userLimit {
		return nil, false
	}
	if userLimit <= store.DefaultPATInstanceInflight && patSlots.insts[instanceID] >= store.DefaultPATInstanceInflight {
		return nil, false
	}
	patSlots.users[userID]++
	patSlots.insts[instanceID]++
	return func() { releasePATQuery(userID, instanceID) }, true
}

func releasePATQuery(userID, instanceID string) {
	patSlots.mu.Lock()
	defer patSlots.mu.Unlock()
	if n := patSlots.users[userID]; n <= 1 {
		delete(patSlots.users, userID)
	} else {
		patSlots.users[userID] = n - 1
	}
	if n := patSlots.insts[instanceID]; n <= 1 {
		delete(patSlots.insts, instanceID)
	} else {
		patSlots.insts[instanceID] = n - 1
	}
}
