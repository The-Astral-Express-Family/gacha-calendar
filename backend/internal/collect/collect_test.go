package collect

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"github.com/The-Astral-Express-Family/gacha-calendar/backend/internal/bili"
	"github.com/The-Astral-Express-Family/gacha-calendar/backend/internal/games"
	"github.com/The-Astral-Express-Family/gacha-calendar/backend/internal/model"
	"github.com/The-Astral-Express-Family/gacha-calendar/backend/internal/parse"
)

// fakeCovers records downloads and always succeeds.
type fakeCovers struct{ saved []string }

func (f *fakeCovers) SaveGame(ctx context.Context, gameID, image string) string {
	return ""
}

func (f *fakeCovers) SavePost(ctx context.Context, postID uint, image string) string {
	f.saved = append(f.saved, image)
	return fmt.Sprintf("/covers/posts/%d.deadbeef.jpg", postID)
}

func testDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{
		Logger: gormlogger.Discard,
	})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := db.AutoMigrate(&model.Post{}, &model.Prediction{}); err != nil {
		t.Fatalf("automigrate: %v", err)
	}
	return db
}

func testCollector(db *gorm.DB) *Collector {
	return &Collector{
		db:     db,
		covers: &fakeCovers{},
		log:    slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
}

func post(t *testing.T, db *gorm.DB, row model.Post) {
	t.Helper()
	if err := db.Create(&row).Error; err != nil {
		t.Fatalf("create post: %v", err)
	}
}

func findPost(t *testing.T, db *gorm.DB, externalID string) model.Post {
	t.Helper()
	var row model.Post
	if err := db.First(&row, "external_id = ?", externalID).Error; err != nil {
		t.Fatalf("load post %s: %v", externalID, err)
	}
	return row
}

func TestHealPostCovers(t *testing.T) {
	db := testDB(t)
	c := testCollector(db)
	now := time.Now().UTC()

	// Backfilled article with neither cover field; its id is in the list.
	post(t, db, model.Post{GameID: "genshin", SourceType: "article", ExternalID: "111",
		Title: "7.1更新说明", PublishTime: now.Add(-48 * time.Hour), FetchedAt: now})
	// Video post with a remote cover URL only.
	post(t, db, model.Post{GameID: "genshin", SourceType: "video", ExternalID: "BV1xx",
		Title: "前瞻回放", PublishTime: now.Add(-24 * time.Hour), FetchedAt: now,
		CoverURL: "https://i0.hdslb.com/bfs/archive/v1.jpg"})
	// Already complete: must stay untouched.
	post(t, db, model.Post{GameID: "genshin", SourceType: "article", ExternalID: "222",
		Title: "7.0更新说明", PublishTime: now.Add(-72 * time.Hour), FetchedAt: now,
		CoverURL: "https://i0.hdslb.com/x.jpg", CoverPath: "/covers/posts/9.abc.jpg"})
	// Article whose id is not on page one of the list: no image available.
	post(t, db, model.Post{GameID: "genshin", SourceType: "article", ExternalID: "999",
		Title: "6.9更新说明", PublishTime: now.Add(-96 * time.Hour), FetchedAt: now})
	// Another game's post: out of scope.
	post(t, db, model.Post{GameID: "wuwa", SourceType: "video", ExternalID: "BV2yy",
		Title: "别家", PublishTime: now, FetchedAt: now,
		CoverURL: "https://i0.hdslb.com/bfs/archive/v2.jpg"})

	articles := []bili.Article{
		{ID: "111", Title: "7.1更新说明", ImageURLs: []string{"https://i0.hdslb.com/bfs/new_dyn/a1.jpg"}},
		{ID: "222", Title: "7.0更新说明"}, // list row without images
	}
	c.healPostCovers(context.Background(), games.Game{ID: games.Genshin, Name: "原神"}, articles)

	if row := findPost(t, db, "111"); row.CoverURL != "https://i0.hdslb.com/bfs/new_dyn/a1.jpg" || row.CoverPath == "" {
		t.Errorf("article 111 not healed: url=%q path=%q", row.CoverURL, row.CoverPath)
	}
	if row := findPost(t, db, "BV1xx"); row.CoverPath == "" || row.CoverURL != "https://i0.hdslb.com/bfs/archive/v1.jpg" {
		t.Errorf("video BV1xx not localized: url=%q path=%q", row.CoverURL, row.CoverPath)
	}
	if row := findPost(t, db, "222"); row.CoverPath != "/covers/posts/9.abc.jpg" {
		t.Errorf("complete post 222 clobbered: path=%q", row.CoverPath)
	}
	if row := findPost(t, db, "999"); row.CoverURL != "" || row.CoverPath != "" {
		t.Errorf("post 999 should stay imageless: url=%q path=%q", row.CoverURL, row.CoverPath)
	}
	if row := findPost(t, db, "BV2yy"); row.CoverPath != "" {
		t.Errorf("other game's post touched: path=%q", row.CoverPath)
	}
}

func TestHealPostCoversCap(t *testing.T) {
	db := testDB(t)
	c := testCollector(db)
	c.covers = &fakeCovers{}
	now := time.Now().UTC()
	for i := 0; i < maxCoverHealPerGame+4; i++ {
		post(t, db, model.Post{GameID: "hsr", SourceType: "video",
			ExternalID: fmt.Sprintf("BV%d", i), Title: "v",
			PublishTime: now.Add(time.Duration(i) * time.Hour), FetchedAt: now,
			CoverURL: fmt.Sprintf("https://i0.hdslb.com/bfs/archive/%d.jpg", i)})
	}
	c.healPostCovers(context.Background(), games.Game{ID: games.HSR, Name: "崩坏：星穹铁道"}, nil)
	if got := len(c.covers.(*fakeCovers).saved); got != maxCoverHealPerGame {
		t.Errorf("downloads = %d, want %d", got, maxCoverHealPerGame)
	}
	var withPath int64
	db.Model(&model.Post{}).Where("cover_path != ''").Count(&withPath)
	if withPath != maxCoverHealPerGame {
		t.Errorf("localized posts = %d, want %d", withPath, maxCoverHealPerGame)
	}
}

// The replay-video post replays its description only: the title ("…前瞻特别
// 节目") would put stream wording inside the launch date's context and make
// the parser reject the very date the description announces. The description
// also mentions 兑换码 — the dynamics noise filter must not eat it.
func TestStoredAnnouncementsVideoDescOnly(t *testing.T) {
	db := testDB(t)
	c := testCollector(db)
	now := time.Now().UTC()
	desc := "《原神》7.2版本「坏灭肇始之时」将于2026年11月4日上线。\n" +
		"本次兑换码将于2026年10月26日12:00:00失效，记得尽快兑换哦~"
	post(t, db, model.Post{GameID: "genshin", SourceType: "video", ExternalID: "BV1p",
		Title:       "《原神》7.2版本「坏灭肇始之时」前瞻特别节目",
		Summary:     desc,
		PublishTime: now.Add(-72 * time.Hour), FetchedAt: now})
	// A dynamic with the same shape keeps the title+summary join and the
	// noise filter.
	post(t, db, model.Post{GameID: "genshin", SourceType: "dynamic", ExternalID: "d1",
		Title: "《原神》7.2版本PV上线", Summary: "7.2版本PV已上线，敬请欣赏。",
		PublishTime: now.Add(-48 * time.Hour), FetchedAt: now})
	post(t, db, model.Post{GameID: "genshin", SourceType: "dynamic", ExternalID: "d2",
		Title: "抽奖动态", Summary: "关注+转发抽3人送周边福利！",
		PublishTime: now.Add(-24 * time.Hour), FetchedAt: now})

	game, _ := games.Get(games.Genshin)
	anns := c.storedAnnouncements(game, now)
	if len(anns) != 2 {
		t.Fatalf("announcements = %d, want 2", len(anns))
	}
	// Newest first: the pv dynamic, then the video.
	if anns[0].Text != "《原神》7.2版本PV上线\n7.2版本PV已上线，敬请欣赏。" {
		t.Errorf("dynamic text = %q, want title+summary", anns[0].Text)
	}
	if anns[1].Text != desc {
		t.Errorf("video text = %q, want description only", anns[1].Text)
	}
}

// An official preview time survives for its own version past the stream date
// (官方公布的时间是事实), and stops carrying once the plan rolls to the next
// version.
func TestCarryOfficialPreviewSameVersion(t *testing.T) {
	db := testDB(t)
	c := testCollector(db)
	updateAt := time.Date(2026, 11, 3, 22, 0, 0, 0, time.UTC) // 2026-11-04 06:00 CST
	start := time.Date(2026, 10, 23, 12, 0, 0, 0, time.UTC)   // 20:00 CST
	end := start.Add(90 * time.Minute)
	prior := model.Prediction{GameID: "genshin", Active: true,
		UpdateStart: &updateAt, PreviewStart: &start, PreviewEnd: &end,
		PreviewConfidence: "official", PreviewEvidence: "官方前瞻公告（明确日期与时间）"}
	if err := db.Create(&prior).Error; err != nil {
		t.Fatalf("create prior: %v", err)
	}
	now := time.Date(2026, 10, 27, 4, 0, 0, 0, time.UTC) // 4 days after the stream

	plan := &parse.Plan{UpdateStart: updateAt, PreviewStart: start.Add(-30 * time.Minute),
		PreviewConfidence: "inferred", PreviewEvidence: "更新时间前两周的周五 19:30"}
	out := c.carryOfficialPreview(games.Genshin, plan, now)
	if out.PreviewConfidence != "official" || !out.PreviewStart.Equal(start) {
		t.Errorf("carried preview = %s %s, want official %s",
			out.PreviewConfidence, out.PreviewStart, start)
	}

	rolled := &parse.Plan{UpdateStart: updateAt.Add(42 * day), PreviewConfidence: "inferred"}
	if out := c.carryOfficialPreview(games.Genshin, rolled, now); out != rolled {
		t.Errorf("cycle roll kept carried preview: %+v", out)
	}
}

func TestCarryOfficialPreviewByTimeAcrossVersionJump(t *testing.T) {
	db := testDB(t)
	c := testCollector(db)
	updateAt := time.Date(2026, 12, 22, 20, 0, 0, 0, time.UTC) // 2026-12-23 04:00 CST
	start := time.Date(2026, 12, 11, 11, 0, 0, 0, time.UTC)    // 2026-12-11 19:00 CST
	end := start.Add(90 * time.Minute)
	prior := model.Prediction{GameID: "wuwa", Version: "4.0", Active: true,
		UpdateStart: &updateAt, PreviewStart: &start, PreviewEnd: &end,
		PreviewConfidence: "official", PreviewEvidence: "官方前瞻公告（明确日期与时间）"}
	if err := db.Create(&prior).Error; err != nil {
		t.Fatalf("create prior: %v", err)
	}
	now := time.Date(2026, 12, 12, 4, 0, 0, 0, time.UTC)

	// Same update cycle even though version label differs (3.8 vs 4.0): carry!
	sameCycle := &parse.Plan{Version: "3.8", UpdateStart: updateAt,
		PreviewStart: start.Add(30 * time.Minute), PreviewConfidence: "inferred"}
	out := c.carryOfficialPreview(games.WuWa, sameCycle, now)
	if out.PreviewConfidence != "official" || !out.PreviewStart.Equal(start) {
		t.Errorf("same cycle dropped carried preview: %+v", out)
	}

	// Rolled to next cycle (+42d): stop carrying!
	nextCycle := &parse.Plan{Version: "4.1", UpdateStart: updateAt.Add(42 * day), PreviewConfidence: "inferred"}
	if out := c.carryOfficialPreview(games.WuWa, nextCycle, now); out != nextCycle {
		t.Errorf("next cycle kept carried preview: %+v", out)
	}
}
