package notification

import (
	"agentflow/internal/botinteraction"
	"agentflow/internal/domain"
	"agentflow/internal/repo"
	"context"
	"errors"
	"testing"
	"time"
)

// fakeDiscordChannel implements Push + DiscordTargetAPI for Target tests.
type fakeDiscordChannel struct {
	fakePushChannel
	guildChannels []botinteraction.DiscordGuildChannel
	dms           map[string]string
	listErr       error
	dmErr         error
}

func (f *fakeDiscordChannel) ListGuildTextChannels(context.Context, string, string) ([]botinteraction.DiscordGuildChannel, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	return append([]botinteraction.DiscordGuildChannel(nil), f.guildChannels...), nil
}

func (f *fakeDiscordChannel) OpenDMChannel(_ context.Context, _, recipientUserID string) (string, error) {
	if f.dmErr != nil {
		return "", f.dmErr
	}
	if f.dms == nil {
		return "dm-" + recipientUserID, nil
	}
	id, ok := f.dms[recipientUserID]
	if !ok {
		return "", errors.New("unknown recipient")
	}
	return id, nil
}

func discordPushFixture(t *testing.T) (*Service, *fakeDiscordChannel, domain.NotificationBot) {
	t.Helper()
	store, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	store.PutUser(domain.User{ID: 42, LoginName: "owner"})
	store.PutUser(domain.User{ID: 43, LoginName: "member", ChineseName: "成员"})
	store.PutProject(domain.Project{ID: "p", OwnerID: 42, Members: []domain.ProjectMember{{UserID: 43, Role: "member"}}})
	svc := New(store)
	svc.PublicURL = "https://platform.example"
	fake := &fakeDiscordChannel{
		fakePushChannel: fakePushChannel{kind: domain.BotChannelDiscord},
		guildChannels: []botinteraction.DiscordGuildChannel{
			{ID: "ch-general", Name: "general", Type: 0},
			{ID: "ch-news", Name: "news", Type: 5},
		},
		dms: map[string]string{"member-im": "dm-channel-1"},
	}
	svc.Interactions.RegisterChannel(fake)
	bot := domain.NotificationBot{
		ID: "cfg-discord", ProjectID: "p", OwnerID: 42, Name: "Discord",
		Channel: domain.BotChannelDiscord, BotID: "app-discord", Enabled: true,
		TenantKey: "guild-1", TenantState: domain.BotTenantLocked, TenantExpected: "guild-1",
	}
	if err = store.SaveNotificationBot(bot, "secret"); err != nil {
		t.Fatal(err)
	}
	bot, _ = store.NotificationBot(bot.ID)
	now := time.Now().UTC()
	token, err := store.NewBotBindingChallenge(bot, "member-im", now, true)
	if err != nil {
		t.Fatal(err)
	}
	code, err := store.ClaimBotBindingChallenge(token, 43, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = store.ConfirmBotUserBinding(bot, "member-im", code, now); err != nil {
		t.Fatal(err)
	}
	return svc, fake, bot
}

func TestDiscordGuildChannelTargetTrialAndWaitingEnqueue(t *testing.T) {
	svc, fake, bot := discordPushFixture(t)
	targets, err := svc.Sessions(context.Background(), bot)
	if err != nil {
		t.Fatal(err)
	}
	foundGuild := false
	for _, tg := range targets {
		if tg.ID == "ch-general" && tg.Type == "group" {
			foundGuild = true
		}
	}
	if !foundGuild {
		t.Fatalf("guild channels missing: %+v", targets)
	}
	target, err := svc.VerifyPushTarget(context.Background(), bot, "ch-general")
	if err != nil || target.ID != "ch-general" || target.Type != "group" || target.VerifiedAt == nil {
		t.Fatalf("verify guild = %+v %v", target, err)
	}
	if fake.count() < 1 || fake.sent[0].ChatID != "ch-general" || fake.sent[0].ChatType != "group" {
		t.Fatalf("trial push = %+v", fake.sent)
	}
	bot.Target = &target
	if err := svc.Store.SaveNotificationBot(bot, ""); err != nil {
		t.Fatal(err)
	}
	bot, _ = svc.Store.NotificationBot(bot.ID)
	if bot.Target == nil || bot.Target.VerifiedAt == nil {
		t.Fatalf("persisted target = %+v", bot.Target)
	}

	run := domain.Run{
		ID: "r-web", Status: "waiting",
		ExecutionContext: domain.TelemetryContext{ProjectID: "p"},
		Nodes:            map[string]*domain.NodeRun{"n1": {NodeID: "n1", Status: "waiting_approval", Attempt: 1}},
		Events:           []domain.RunEvent{{ID: "e1", NodeID: "n1", Type: "gate.waiting", Timestamp: time.Now().UTC()}},
	}
	run.WorkflowSnapshot = domain.WorkflowDefinition{
		ID: "wf", ProjectID: "p", Name: "Web LOOP",
		Notifications: []domain.NotificationBinding{{BotID: bot.ID, Scope: "run", Events: []string{"succeeded", "waiting"}}},
		Nodes:         []domain.WorkflowNode{{ID: "n1", Name: "Gate", Type: "approval"}},
	}
	if err := svc.Store.PutRun(run); err != nil {
		t.Fatal(err)
	}
	items, err := svc.Store.NotificationDeliveries("p")
	if err != nil {
		t.Fatal(err)
	}
	var waiting *domain.NotificationDelivery
	for i := range items {
		if items[i].EventType == "waiting" && items[i].Origin == "" {
			waiting = &items[i]
			break
		}
	}
	if waiting == nil || waiting.TargetID != "ch-general" || waiting.TargetType != "group" {
		t.Fatalf("waiting card enqueue = %+v", items)
	}
	drain(t, svc)
	items, _ = svc.Store.NotificationDeliveries("p")
	for _, item := range items {
		if item.ID == waiting.ID && item.Status != "sent" {
			t.Fatalf("waiting delivery status = %s detail=%s", item.Status, item.LastError)
		}
	}
}

func TestDiscordRejectsUserIDAsChannelTarget(t *testing.T) {
	svc, _, bot := discordPushFixture(t)
	// Raw unbound user snowflake must not verify as a channel without DM open.
	if _, err := svc.VerifyPushTarget(context.Background(), bot, "raw-user-snowflake"); !errors.Is(err, ErrPushTargetUnverified) {
		t.Fatalf("raw user id accepted: %v", err)
	}
}

func TestDiscordSessionsListsAllGuildChannelsDespiteAllowlist(t *testing.T) {
	svc, _, bot := discordPushFixture(t)
	bot.AllowedChannelIDs = []string{"ch-news"}
	if err := svc.Store.SaveNotificationBot(bot, ""); err != nil {
		t.Fatal(err)
	}
	bot, _ = svc.Store.NotificationBot(bot.ID)
	targets, err := svc.Sessions(context.Background(), bot)
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]bool{}
	for _, tg := range targets {
		ids[tg.ID] = true
	}
	if !ids["ch-general"] || !ids["ch-news"] {
		t.Fatalf("Sessions must list all locked-guild text channels, ignore AllowedChannelIDs: %+v", targets)
	}
	// Verified group Target outside the live API list is still re-surfaced.
	now := time.Now().UTC()
	bot.Target = &domain.BotChat{ID: "ch-archived", Name: "#archived", Type: "group", VerifiedAt: &now}
	if err := svc.Store.SaveNotificationBot(bot, ""); err != nil {
		t.Fatal(err)
	}
	bot, _ = svc.Store.NotificationBot(bot.ID)
	targets, err = svc.Sessions(context.Background(), bot)
	if err != nil {
		t.Fatal(err)
	}
	foundArchived := false
	for _, tg := range targets {
		if tg.ID == "ch-archived" {
			foundArchived = true
		}
	}
	if !foundArchived {
		t.Fatalf("verified group Target missing from Sessions: %+v", targets)
	}
}

func TestDiscordBoundUserOpensDMChannelTarget(t *testing.T) {
	svc, fake, bot := discordPushFixture(t)
	target, err := svc.VerifyPushTarget(context.Background(), bot, "member-im")
	if err != nil {
		t.Fatal(err)
	}
	if target.ID != "dm-channel-1" || target.Type != "single" || target.VerifiedAt == nil {
		t.Fatalf("dm target = %+v", target)
	}
	if target.ID == "member-im" {
		t.Fatal("stored raw user snowflake as Target")
	}
	if fake.sent[len(fake.sent)-1].ChatID != "dm-channel-1" {
		t.Fatalf("trial chat = %q", fake.sent[len(fake.sent)-1].ChatID)
	}
}

func TestDiscordCheckDeliveryTargetAllowsVerifiedGuild(t *testing.T) {
	svc, _, bot := discordPushFixture(t)
	now := time.Now().UTC()
	bot.Target = &domain.BotChat{ID: "ch-general", Name: "#general", Type: "group", VerifiedAt: &now}
	if err := svc.Store.SaveNotificationBot(bot, ""); err != nil {
		t.Fatal(err)
	}
	bot, _ = svc.Store.NotificationBot(bot.ID)
	item := domain.NotificationDelivery{TargetID: "ch-general", TargetType: "group", EventType: "waiting"}
	if _, err := svc.checkDeliveryTarget(bot, item); err != nil {
		t.Fatalf("verified guild target rejected: %v", err)
	}
}
