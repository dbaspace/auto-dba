package alert

import (
	"context"
	"net"
	"regexp"
	"strconv"
	"strings"

	"auto-dba/internal/store"
)

// Only simple scrape-down rules are eligible. Aggregate and quorum rules
// must keep firing even when they carry an FE instance label.
var feScrapeDown = regexp.MustCompile(`^\s*up\s*(\{[^{}]*\})?\s*==\s*0\s*$`)

type maintenanceEndpoint struct{ tenant, job, instance string }

func maintenanceEndpoints(ctx context.Context, db *store.DB) (map[maintenanceEndpoint]bool, error) {
	rows, err := db.QueryContext(ctx, `SELECT COALESCE(c.tenant_id,''),c.name,n.host,COALESCE(NULLIF(n.http_port,0),NULLIF(c.fe_http_port,0),8030)
 FROM tbl_sr_node_maintenances m JOIN tbl_sr_clusters c ON c.id=m.cluster_id
 JOIN tbl_sr_nodes n ON n.cluster_id=c.id AND n.id=m.node_id AND n.host=m.host
 WHERE m.ended_at=0 AND m.expected_end_at>EXTRACT(EPOCH FROM CURRENT_TIMESTAMP) AND m.status='active' AND n.component='fe' AND n.status='stopped'`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := map[maintenanceEndpoint]bool{}
	for rows.Next() {
		var k maintenanceEndpoint
		var host string
		var port int
		if err := rows.Scan(&k.tenant, &k.job, &host, &port); err != nil {
			return nil, err
		}
		k.instance = net.JoinHostPort(host, strconv.Itoa(port))
		result[k] = true
	}
	return result, rows.Err()
}
func muteMaintainedFE(endpoints map[maintenanceEndpoint]bool, rule store.AlertRule, labels map[string]string) bool {
	return len(endpoints) > 0 && strings.EqualFold(labels["app"], "fe-StarRocks") &&
		endpoints[maintenanceEndpoint{rule.TenantID, labels["job"], labels["instance"]}] && feScrapeDown.MatchString(rule.EvalExpr())
}
