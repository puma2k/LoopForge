package httpapi

import (
	"agentflow/internal/domain"
	"agentflow/internal/repo"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"net/http"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

type businessDomainsHandlers struct {
	*deps
	reports businessReportCache
}

var businessDomainIDPattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$`)

func hasBusinessUser(ids []int64, id int64) bool {
	return id > 0 && slices.Contains(ids, id)
}
func (h *businessDomainsHandlers) canView(d domain.BusinessDomain, id int64, admin bool) bool {
	return admin || hasBusinessUser(d.ManagerIDs, id) || hasBusinessUser(d.ViewerIDs, id)
}
func (h *businessDomainsHandlers) domains(c *gin.Context) {
	id, admin := businessDomainIdentity(h.deps, c.Request)
	if c.Request.Method == http.MethodGet {
		items, err := h.repo.BusinessDomains()
		if err != nil {
			respond(c, err)
			return
		}
		out := []map[string]any{}
		for _, d := range items {
			out = append(out, map[string]any{"domain": d, "canManage": admin || hasBusinessUser(d.ManagerIDs, id), "canView": h.canView(d, id, admin)})
		}
		c.JSON(200, map[string]any{"items": out, "canAdmin": admin, "userId": id})
		return
	}
	var v domain.BusinessDomain
	if !decode(c, &v) {
		return
	}
	v.ID = strings.TrimSpace(v.ID)
	v.Name = strings.TrimSpace(v.Name)
	v.Description = strings.TrimSpace(v.Description)
	if !businessDomainIDPattern.MatchString(v.ID) || v.ID == "all" || v.ID == "unclassified" || v.Name == "" || len([]rune(v.Name)) > 100 || len([]rune(v.Description)) > 2000 {
		c.JSON(400, gin.H{"error": "The logo must be 1-64 letters, numbers, underscores or dashes; the name must be 1-100 words, and the description must not exceed 2000 words"})
		return
	}
	old, err := h.repo.BusinessDomain(v.ID)
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		respond(c, err)
		return
	}
	createOnly := c.Query("createOnly") == "true"
	if createOnly && err == nil {
		c.JSON(409, gin.H{"error": "Business domain ID already exists"})
		return
	}
	if !admin {
		if err != nil || !hasBusinessUser(old.ManagerIDs, id) {
			c.JSON(403, gin.H{"error": "Only the platform administrator or the administrator of this business domain can maintain the business domain"})
			return
		}
		if v.Active != old.Active || !reflect.DeepEqual(v.ManagerIDs, old.ManagerIDs) {
			c.JSON(403, gin.H{"error": "Only platform administrators can adjust business domain status and administrators"})
			return
		}
	}
	seen := map[int64]bool{}
	for _, ids := range [][]int64{v.ManagerIDs, v.ViewerIDs} {
		for _, uid := range ids {
			if uid <= 0 || seen[uid] {
				c.JSON(400, gin.H{"error": "Administrators and viewers must be unique and valid users"})
				return
			}
			if _, ok := h.repo.User(uid); !ok {
				c.JSON(400, gin.H{"error": "Authorized user does not exist"})
				return
			}
			seen[uid] = true
		}
	}
	var expected *time.Time
	if err == nil && !createOnly {
		expected = &old.UpdatedAt
	}
	if err := h.repo.PutBusinessDomain(v, expected); err != nil {
		if errors.Is(err, repo.ErrBusinessDomainConflict) {
			c.JSON(409, gin.H{"error": err.Error()})
			return
		}
		if errors.Is(err, gorm.ErrDuplicatedKey) {
			c.JSON(409, gin.H{"error": "Business domain name already exists"})
		} else {
			respond(c, err)
		}
		return
	}
	saved, err := h.repo.BusinessDomain(v.ID)
	if err != nil {
		respond(c, err)
		return
	}
	c.JSON(200, saved)
}
func (h *businessDomainsHandlers) report(c *gin.Context) {
	uid, admin := businessDomainIdentity(h.deps, c.Request)
	domains, err := h.repo.BusinessDomains()
	if err != nil {
		respond(c, err)
		return
	}
	requested := strings.TrimSpace(c.Query("businessDomainId"))
	if requested == "" {
		requested = "all"
	}
	visible := map[string]bool{}
	for _, d := range domains {
		if h.canView(d, uid, admin) {
			visible[d.ID] = true
		}
	}
	if requested != "all" && requested != "unclassified" {
		found := false
		for _, d := range domains {
			if d.ID == requested {
				found = true
			}
		}
		if !found {
			c.JSON(404, gin.H{"error": "Business domain does not exist"})
			return
		}
		if !visible[requested] {
			c.JSON(403, gin.H{"error": "Not authorized to view the summary of this business domain"})
			return
		}
	}
	filter, err := businessReportFilter(c.Request.URL.Query())
	if err != nil {
		c.JSON(400, gin.H{"error": err.Error()})
		return
	}
	projects := h.repo.Projects()
	for _, p := range projects {
		selected := requested == "all" || requested == p.BusinessDomainID || (requested == "unclassified" && p.BusinessDomainID == "")
		allowed := admin || visible[p.BusinessDomainID] || (p.BusinessDomainID == "" && uid > 0 && p.OwnerID == uid)
		if selected && allowed {
			filter.ProjectIDs = append(filter.ProjectIDs, p.ID)
		}
	}
	result, err := h.cachedBusinessReport(businessReportCacheKey(requested, filter, projects, domains), func() (domain.BusinessDomainReport, error) {
		return h.repo.BusinessDomainReport(filter, projects, domains)
	})
	if err != nil {
		respond(c, err)
		return
	}
	c.JSON(200, result)
}

// businessReportFilter parses the query parameters for business domain summary: the time zone defaults to UTC and must be the IANA time zone.
// The granularity defaults to day and can only be day/week/month. from/to is an optional RFC3339 time and cannot be in reverse order.
// The returned ProjectIDs are empty slices, populated by the caller based on the visible range.
func businessReportFilter(query url.Values) (domain.AnalyticsFilter, error) {
	filter := domain.AnalyticsFilter{ProjectIDs: []string{}, Grain: strings.TrimSpace(query.Get("grain"))}
	filter.TimeZone = strings.TrimSpace(query.Get("timeZone"))
	if filter.TimeZone == "" {
		filter.TimeZone = "UTC"
	}
	if _, err := time.LoadLocation(filter.TimeZone); err != nil || filter.TimeZone == "Local" {
		return filter, errors.New("timeZone must be a valid IANA time zone")
	}
	if filter.Grain == "" {
		filter.Grain = "day"
	}
	if filter.Grain != "day" && filter.Grain != "week" && filter.Grain != "month" {
		return filter, errors.New("grain must be day, week, or month")
	}
	for _, target := range []struct {
		key   string
		value *time.Time
	}{{"from", &filter.From}, {"to", &filter.To}} {
		if raw := query.Get(target.key); raw != "" {
			at, err := time.Parse(time.RFC3339, raw)
			if err != nil {
				return filter, errors.New("Time must be in RFC3339 format")
			}
			*target.value = at
		}
	}
	if !filter.From.IsZero() && !filter.To.IsZero() && filter.From.After(filter.To) {
		return filter, errors.New("Start time cannot be later than end time")
	}
	return filter, nil
}

// businessReportCacheTTL is only used to merge repeated openings at the same moment: the report itself is still managed by the same
// Function calculation, the numerical caliber remains unchanged. The business domain name/start/stop, project name and ownership are all entered into the key. Change them immediately.
// Recalculation; running and demand data up to 10s late.
const businessReportCacheTTL = 10 * time.Second
const businessReportCacheMaxEntries = 128

type businessReportCacheEntry struct {
	at     time.Time
	result domain.BusinessDomainReport
}

type businessReportCall struct {
	done   chan struct{}
	result domain.BusinessDomainReport
	err    error
}

type businessReportCache struct {
	mu       sync.Mutex
	entries  map[string]businessReportCacheEntry
	inflight map[string]*businessReportCall
}

func businessReportCacheKey(requested string, filter domain.AnalyticsFilter, projects []domain.Project, domains []domain.BusinessDomain) string {
	ids := append([]string(nil), filter.ProjectIDs...)
	sort.Strings(ids)
	// The report directly displays these fields of the business domain and the selected project: they are hashed together into the key, and any write
	// After the path (business domain editing, project ownership change, MCP tool) is changed, the old results will not be hit.
	selected := map[string]bool{}
	for _, id := range ids {
		selected[id] = true
	}
	sum := sha256.New()
	for _, d := range domains {
		active := "0"
		if d.Active {
			active = "1"
		}
		sum.Write([]byte("d\x00" + d.ID + "\x00" + d.Name + "\x00" + active + "\x01"))
	}
	for _, p := range projects {
		if selected[p.ID] {
			sum.Write([]byte("p\x00" + p.ID + "\x00" + p.Name + "\x00" + p.BusinessDomainID + "\x01"))
		}
	}
	catalog := hex.EncodeToString(sum.Sum(nil))
	stamp := func(at time.Time) string {
		if at.IsZero() {
			return ""
		}
		return at.UTC().Format(time.RFC3339Nano)
	}
	// It can be seen that the item collection and query parameters together constitute the key: different permissions will not reuse each other's results.
	return strings.Join([]string{requested, filter.Grain, filter.TimeZone, stamp(filter.From), stamp(filter.To), strings.Join(ids, ","), catalog}, "\x00")
}

// cachedBusinessReport hits the successful result within 10s and allows concurrent requests of the same caliber to share it once
// Computing (first screen opening, multiple people refreshing at the same time). Failure is not cached, and the caller still gets the same calculation result.
func (h *businessDomainsHandlers) cachedBusinessReport(key string, build func() (domain.BusinessDomainReport, error)) (domain.BusinessDomainReport, error) {
	c := &h.reports
	c.mu.Lock()
	if c.entries == nil {
		c.entries = map[string]businessReportCacheEntry{}
		c.inflight = map[string]*businessReportCall{}
	}
	if entry, ok := c.entries[key]; ok {
		if time.Since(entry.at) < businessReportCacheTTL {
			c.mu.Unlock()
			return entry.result, nil
		}
		delete(c.entries, key)
	}
	if call, ok := c.inflight[key]; ok {
		c.mu.Unlock()
		<-call.done
		return call.result, call.err
	}
	call := &businessReportCall{done: make(chan struct{})}
	c.inflight[key] = call
	c.mu.Unlock()

	// If build panics, waiters must still be released and the key freed;
	// otherwise every later request for this key would block forever.
	finished := false
	defer func() {
		c.mu.Lock()
		if !finished {
			call.err = errors.New("Business domain report calculation failed")
		}
		delete(c.inflight, key)
		close(call.done)
		c.mu.Unlock()
	}()
	result, err := build()
	finished = true

	c.mu.Lock()
	call.result, call.err = result, err
	if err == nil {
		now := time.Now()
		c.entries[key] = businessReportCacheEntry{at: now, result: result}
		if len(c.entries) > businessReportCacheMaxEntries {
			for k, entry := range c.entries {
				if now.Sub(entry.at) >= businessReportCacheTTL {
					delete(c.entries, k)
				}
			}
		}
	}
	c.mu.Unlock()
	return result, err
}
