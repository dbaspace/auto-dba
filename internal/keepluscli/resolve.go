package keepluscli

import (
	"fmt"
	"strings"
)

// ResolveDatabase 把库名或 id 解析成目录中的 id。同名多于一个时要求改用 id。
func ResolveDatabase(dbs []Database, key string) (string, error) {
	key = strings.TrimSpace(key)
	if key == "" {
		return "", fmt.Errorf("请指定数据库")
	}
	var byName []Database
	for _, db := range dbs {
		if db.ID == key {
			return db.ID, nil
		}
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
	return key, nil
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
