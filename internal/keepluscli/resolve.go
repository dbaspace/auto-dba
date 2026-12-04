package keepluscli

import (
	"fmt"
	"strings"
)

// ResolveDatabase 把库名、id 或「域名/库名」解析成目录中的 id。
// 库名在目录里只有一个时仍返回该 id。只给出域名且该域名下有多个库时列出库名，不挑选。
func ResolveDatabase(dbs []Database, key string) (string, error) {
	key = strings.TrimSpace(key)
	if key == "" {
		return "", fmt.Errorf("请指定数据库")
	}
	for _, db := range dbs {
		if db.ID == key {
			return db.ID, nil
		}
	}
	if domain, name, ok := splitDomainDatabase(key); ok {
		var hit []Database
		for _, db := range dbs {
			if strings.EqualFold(db.DBName, name) && domainBound(db, domain) {
				hit = append(hit, db)
			}
		}
		if len(hit) == 1 {
			return hit[0].ID, nil
		}
		if len(hit) > 1 {
			return "", fmt.Errorf("库名 %s 在域名 %s 上不唯一，请改用 id", name, domain)
		}
		return "", fmt.Errorf("域名 %s 上没有库 %s", domain, name)
	}
	var byName []Database
	for _, db := range dbs {
		if strings.EqualFold(db.DBName, key) {
			byName = append(byName, db)
		}
	}
	if len(byName) == 1 {
		return byName[0].ID, nil
	}
	if len(byName) > 1 {
		return "", fmt.Errorf("库名 %s 不唯一，请改用 id", key)
	}
	var byDomain []Database
	for _, db := range dbs {
		if domainBound(db, key) {
			byDomain = append(byDomain, db)
		}
	}
	if len(byDomain) == 1 {
		return byDomain[0].ID, nil
	}
	if len(byDomain) > 1 {
		names := make([]string, 0, len(byDomain))
		for _, db := range byDomain {
			names = append(names, db.DBName)
		}
		return "", fmt.Errorf("域名 %s 上有多个库：%s，请写成 域名/库名", key, strings.Join(names, "、"))
	}
	return key, nil
}

func splitDomainDatabase(key string) (string, string, bool) {
	domain, name, ok := strings.Cut(key, "/")
	domain = strings.TrimSpace(domain)
	name = strings.TrimSpace(name)
	if !ok || domain == "" || name == "" || strings.Contains(name, "/") {
		return "", "", false
	}
	return domain, name, true
}

func domainBound(db Database, domain string) bool {
	domain = strings.TrimSpace(domain)
	if domain == "" {
		return false
	}
	for _, item := range db.Domains {
		if strings.EqualFold(strings.TrimSpace(item), domain) {
			return true
		}
	}
	return false
}

// ResolveInstance 把实例名或 id 解析成目录中的 id。同名多于一个时要求改用 id。
func ResolveInstance(list []Instance, key string) (string, error) {
	key = strings.TrimSpace(key)
	if key == "" {
		return "", fmt.Errorf("请指定实例")
	}
	var byName []Instance
	for _, it := range list {
		if it.ID == key {
			return it.ID, nil
		}
		if strings.EqualFold(it.Name, key) {
			byName = append(byName, it)
		}
	}
	if len(byName) == 1 {
		return byName[0].ID, nil
	}
	if len(byName) > 1 {
		return "", fmt.Errorf("实例名 %s 不唯一，请改用 id", key)
	}
	return key, nil
}
