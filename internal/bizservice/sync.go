package bizservice

import (
	"fmt"
	"strings"
)

const (
	StatusActive   = "active"
	StatusRetired  = "retired"
	KindDeployment = "deployments"
	KindService    = "services"
)

// Service 是本地业务服务。同步只新增，不改已有名称和状态。
type Service struct {
	ID          string
	TenantID    string
	Name        string
	Code        string
	Owner       string
	Description string
	Status      string
}

// Runtime 是一条运行位置。身份是集群、命名空间、对象类型和对象名。
type Runtime struct {
	ID           string
	ServiceID    string
	TenantID     string
	EnvID        string
	ClusterID    string
	Namespace    string
	Kind         string
	Name         string
	Missing      bool
	LastSyncedAt string
}

// Object 是从集群读到的一个 Deployment 或 Service。
type Object struct {
	Namespace string
	Kind      string
	Name      string
}

// Scope 是这一次同步成功拉到的范围。Namespaces 为空表示该集群除系统命名空间外的全部。
type Scope struct {
	TenantID   string
	ClusterID  string
	EnvID      string
	Namespaces []string
}

// Result 是同步计数。
type Result struct {
	Created  int `json:"created"`
	Merged   int `json:"merged"`
	Existing int `json:"existing"`
	Missing  int `json:"missing"`
	Skipped  int `json:"skipped"`
}

// Fold 是同步时被收进另一个服务的版本名行。
type Fold struct {
	FromID string
	ToID   string
}

// Page 是一页集群对象。
type Page struct {
	Items []Object
	Next  string
}

// IsSystemNamespace 未指定命名空间时默认同步跳过这些命名空间。
func IsSystemNamespace(ns string) bool {
	switch strings.TrimSpace(ns) {
	case "kube-system", "kube-public", "kube-node-lease":
		return true
	default:
		return false
	}
}

// CollectPages 按 continue 拉全。某一页失败则整次失败，调用方不得写入。
func CollectPages(fetch func(cont string) (Page, error)) ([]Object, error) {
	var all []Object
	cont := ""
	guard := map[string]int{}
	for {
		page, err := fetch(cont)
		if err != nil {
			return nil, err
		}
		all = append(all, page.Items...)
		next := strings.TrimSpace(page.Next)
		if next == "" || next == cont {
			break
		}
		if guard[next] > 2 {
			break
		}
		guard[next]++
		cont = next
	}
	return all, nil
}

// CanonicalName 去掉末尾一次 -v1 或 -v2。中间的版本号和 -v3、-v10 保留。
func CanonicalName(name string) string {
	n := strings.TrimSpace(name)
	lower := strings.ToLower(n)
	for _, suf := range []string{"-v2", "-v1"} {
		if strings.HasSuffix(lower, suf) && len(n) > len(suf) {
			return strings.TrimSpace(n[:len(n)-len(suf)])
		}
	}
	return n
}

func versionedName(name string) bool {
	return CanonicalName(name) != strings.TrimSpace(name)
}

// endsWithV2 只认末尾的 -v2。-v1、-v3、-v10 和中间的 -v2 都不是。
func endsWithV2(name string) bool {
	n := strings.TrimSpace(name)
	return len(n) > len("-v2") && strings.HasSuffix(strings.ToLower(n), "-v2")
}

// IsFrontend 判断去掉版本后缀后是否为前端服务。
// 以 fe- 开头、名称是 fe、以 -fe 结尾或中间有 -fe- 时为真。frontend、feature 不是。
func IsFrontend(name string) bool {
	n := strings.ToLower(CanonicalName(name))
	if n == "" {
		return false
	}
	if n == "fe" || strings.HasPrefix(n, "fe-") {
		return true
	}
	return strings.HasSuffix(n, "-fe") || strings.Contains(n, "-fe-")
}

// MergeSync 列表失败时原样返回，不标缺失。
func MergeSync(listErr error, services []Service, runtimes []Runtime, objects []Object, scope Scope, now string, newID func() string) ([]Service, []Runtime, Result, []Fold, error) {
	if listErr != nil {
		return append([]Service(nil), services...), append([]Runtime(nil), runtimes...), Result{}, nil, listErr
	}
	s, r, res, folds := Apply(services, runtimes, objects, scope, now, newID)
	return s, r, res, folds, nil
}

// Apply 把集群对象并入本地服务。服务名用去掉末尾 -v1/-v2 的规范名，运行位置仍记原始对象名。
// 已有运行位置只更新同步时间并清缺失，不改业务字段。前端服务不新建，也不标成缺失。
func Apply(services []Service, runtimes []Runtime, objects []Object, scope Scope, now string, newID func() string) ([]Service, []Runtime, Result, []Fold) {
	if newID == nil {
		n := 0
		newID = func() string {
			n++
			return fmt.Sprintf("id-%d", n)
		}
	}
	outSvc := append([]Service(nil), services...)
	outRT := append([]Runtime(nil), runtimes...)
	outSvc, outRT, folds := dropV2(outSvc, outRT)
	foldedSvc, foldedRT, more := foldVersionedServices(outSvc, outRT)
	outSvc, outRT = foldedSvc, foldedRT
	folds = append(folds, more...)
	nameIndex := map[string]int{}
	for i := range outSvc {
		nameIndex[strings.ToLower(outSvc[i].Name)] = i
	}
	svcName := map[string]string{}
	for _, s := range outSvc {
		svcName[s.ID] = s.Name
	}
	rtIndex := map[string]int{}
	for i := range outRT {
		rtIndex[runtimeKey(outRT[i])] = i
	}
	seen := map[string]bool{}
	var res Result
	for _, obj := range objects {
		name := strings.TrimSpace(obj.Name)
		kind := strings.TrimSpace(obj.Kind)
		if name == "" || !knownKind(kind) || !namespaceInScope(obj.Namespace, scope) {
			continue
		}
		if endsWithV2(name) || IsFrontend(name) {
			res.Skipped++
			continue
		}
		canon := CanonicalName(name)
		key := objectKey(scope.ClusterID, obj.Namespace, kind, name)
		seen[key] = true
		if idx, ok := rtIndex[key]; ok {
			outRT[idx].Missing = false
			outRT[idx].LastSyncedAt = now
			res.Existing++
			continue
		}
		if si, ok := nameIndex[strings.ToLower(canon)]; ok {
			rt := Runtime{
				ID: newID(), ServiceID: outSvc[si].ID, TenantID: scope.TenantID,
				EnvID: scope.EnvID, ClusterID: scope.ClusterID, Namespace: obj.Namespace,
				Kind: kind, Name: name, LastSyncedAt: now,
			}
			outRT = append(outRT, rt)
			rtIndex[key] = len(outRT) - 1
			res.Merged++
			continue
		}
		svc := Service{ID: newID(), TenantID: scope.TenantID, Name: canon, Status: StatusActive}
		outSvc = append(outSvc, svc)
		nameIndex[strings.ToLower(canon)] = len(outSvc) - 1
		svcName[svc.ID] = svc.Name
		rt := Runtime{
			ID: newID(), ServiceID: svc.ID, TenantID: scope.TenantID,
			EnvID: scope.EnvID, ClusterID: scope.ClusterID, Namespace: obj.Namespace,
			Kind: kind, Name: name, LastSyncedAt: now,
		}
		outRT = append(outRT, rt)
		rtIndex[key] = len(outRT) - 1
		res.Created++
	}
	for i := range outRT {
		r := &outRT[i]
		if r.ClusterID == "" || r.ClusterID != scope.ClusterID || !knownKind(r.Kind) {
			continue
		}
		if !namespaceInScope(r.Namespace, scope) {
			continue
		}
		if IsFrontend(r.Name) || IsFrontend(svcName[r.ServiceID]) {
			continue
		}
		if seen[objectKey(r.ClusterID, r.Namespace, r.Kind, r.Name)] {
			continue
		}
		r.Missing = true
		res.Missing++
	}
	return outSvc, outRT, res, folds
}

// dropV2 删掉名称或对象名以 -v2 结尾的服务和运行位置。不带 -v2 的同名服务留下。
// 授权改挂到那个服务；没有则只记下来由调用方删掉授权。人工改成别的名称的服务不删。
func dropV2(services []Service, runtimes []Runtime) ([]Service, []Runtime, []Fold) {
	keeper := map[string]string{}
	for _, s := range services {
		if endsWithV2(s.Name) {
			continue
		}
		key := strings.ToLower(CanonicalName(s.Name))
		if key == "" {
			continue
		}
		if _, ok := keeper[key]; !ok {
			keeper[key] = s.ID
		}
	}
	drop := map[string]string{}
	var folds []Fold
	keptSvc := make([]Service, 0, len(services))
	for _, s := range services {
		if !endsWithV2(s.Name) {
			keptSvc = append(keptSvc, s)
			continue
		}
		to := keeper[strings.ToLower(CanonicalName(s.Name))]
		drop[s.ID] = to
		folds = append(folds, Fold{FromID: s.ID, ToID: to})
	}
	keptRT := make([]Runtime, 0, len(runtimes))
	for _, rt := range runtimes {
		if endsWithV2(rt.Name) {
			continue
		}
		if to, ok := drop[rt.ServiceID]; ok {
			if to == "" {
				continue
			}
			rt.ServiceID = to
		}
		keptRT = append(keptRT, rt)
	}
	return keptSvc, keptRT, folds
}

// foldVersionedServices 把仍以 -v1 结尾的服务并入规范名。-v2 已在 dropV2 去掉。人工改成别的名称的行不在此列。
func foldVersionedServices(services []Service, runtimes []Runtime) ([]Service, []Runtime, []Fold) {
	type bucket struct {
		idxs []int
	}
	groups := map[string]*bucket{}
	var order []string
	for i, s := range services {
		key := strings.ToLower(CanonicalName(s.Name))
		if key == "" {
			continue
		}
		b, ok := groups[key]
		if !ok {
			b = &bucket{}
			groups[key] = b
			order = append(order, key)
		}
		b.idxs = append(b.idxs, i)
	}
	drop := map[int]bool{}
	var folds []Fold
	for _, key := range order {
		b := groups[key]
		keeper := -1
		for _, i := range b.idxs {
			if !versionedName(services[i].Name) {
				keeper = i
				break
			}
		}
		if keeper < 0 {
			keeper = b.idxs[0]
			services[keeper].Name = CanonicalName(services[keeper].Name)
		}
		for _, i := range b.idxs {
			if i == keeper || !versionedName(services[i].Name) {
				continue
			}
			drop[i] = true
			folds = append(folds, Fold{FromID: services[i].ID, ToID: services[keeper].ID})
			for r := range runtimes {
				if runtimes[r].ServiceID == services[i].ID {
					runtimes[r].ServiceID = services[keeper].ID
				}
			}
		}
	}
	out := make([]Service, 0, len(services))
	for i, s := range services {
		if drop[i] {
			continue
		}
		out = append(out, s)
	}
	return out, runtimes, folds
}

func knownKind(kind string) bool {
	return kind == KindDeployment || kind == KindService
}

func namespaceInScope(ns string, scope Scope) bool {
	if len(scope.Namespaces) == 0 {
		return !IsSystemNamespace(ns)
	}
	for _, n := range scope.Namespaces {
		if n == ns {
			return true
		}
	}
	return false
}

func objectKey(cluster, ns, kind, name string) string {
	return cluster + "\n" + ns + "\n" + kind + "\n" + name
}

func runtimeKey(r Runtime) string {
	return objectKey(r.ClusterID, r.Namespace, r.Kind, r.Name)
}
