package main

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

const newPolicyID int64 = -1

// 调度和快照在持有 Monitor.mu 时读取策略。
func (m *Monitor) policy(n Node) Policy {
	return m.policies[n.PolicyID].Policy
}

func (m *Monitor) policyList() []SavedPolicy {
	list := make([]SavedPolicy, 0, len(m.policies))
	for _, p := range m.policies {
		list = append(list, p)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].ID < list[j].ID })
	counts := map[int64]int{}
	for _, n := range m.nodes {
		counts[n.PolicyID]++
	}
	for i := range list {
		list[i].Nodes = counts[list[i].ID]
	}
	return list
}

func (m *Monitor) savePolicy(id int64, name string, p Policy) (SavedPolicy, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := p.valid(); err != nil {
		return SavedPolicy{}, err
	}
	if id != newPolicyID {
		if _, ok := m.policies[id]; !ok {
			return SavedPolicy{}, fmt.Errorf("策略已不存在")
		}
	}
	name = strings.TrimSpace(name)
	if id == 0 {
		name = defaultPolicyName
	}
	if name == "" || id != 0 && name == defaultPolicyName {
		return SavedPolicy{}, fmt.Errorf("请填写非空且不与全局默认策略重名的策略名称")
	}
	for _, existing := range m.policies {
		if existing.ID != id && existing.Name == name {
			return SavedPolicy{}, fmt.Errorf("策略名称已存在")
		}
	}
	var err error
	if id == newPolicyID {
		var result sql.Result
		result, err = m.db.Exec("INSERT INTO policies(name,data) VALUES(?,?)", name, encode(p))
		if err == nil {
			id, err = result.LastInsertId()
		}
	} else {
		_, err = m.db.Exec("UPDATE policies SET name=?,data=? WHERE id=?", name, encode(p), id)
	}
	if err != nil {
		return SavedPolicy{}, err
	}
	saved := SavedPolicy{ID: id, Name: name, Policy: p}
	m.policies[id] = saved
	for _, t := range m.nodes {
		if t.PolicyID == id {
			m.reschedule(t)
		}
	}
	m.dirty = true
	wake(m.wake)
	return saved, nil
}

func (m *Monitor) deletePolicy(id int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if id == 0 {
		return fmt.Errorf("全局默认策略不能删除")
	}
	if _, ok := m.policies[id]; !ok {
		return fmt.Errorf("策略已不存在")
	}
	count := 0
	for _, n := range m.nodes {
		if n.PolicyID == id {
			count++
		}
	}
	if count != 0 {
		return fmt.Errorf("策略仍被 %d 个节点使用，请先为这些节点更换策略", count)
	}
	if _, err := m.db.Exec("DELETE FROM policies WHERE id=?", id); err != nil {
		return err
	}
	delete(m.policies, id)
	m.dirty = true
	return nil
}

func (m *Monitor) defaultPolicy() Policy {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.policies[0].Policy
}

func (m *Monitor) loadPolicies() error {
	if _, err := m.db.Exec("INSERT OR IGNORE INTO policies(id,name,data) VALUES(0,?,?)", defaultPolicyName, encode(preset(1))); err != nil {
		return err
	}
	rows, err := m.db.Query("SELECT id,name,data FROM policies")
	if err != nil {
		return err
	}
	defer rows.Close()
	m.policies = map[int64]SavedPolicy{}
	for rows.Next() {
		var p SavedPolicy
		var raw string
		if err := rows.Scan(&p.ID, &p.Name, &raw); err != nil {
			return err
		}
		if err := json.Unmarshal([]byte(raw), &p.Policy); err != nil {
			return err
		}
		if err := p.Policy.valid(); err != nil {
			return fmt.Errorf("策略 %s 无效：%w", p.Name, err)
		}
		m.policies[p.ID] = p
	}
	return rows.Err()
}
