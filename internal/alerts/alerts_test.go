package alerts

import (
	"context"
	"errors"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dev-bramwel/Bliss-Atelier-Perfumes/internal/migration"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestNormalizeEmail(t *testing.T) {
	got, err := NormalizeEmail("  Buyer.One@Example.COM ")
	if err != nil || got != "buyer.one@example.com" {
		t.Fatalf("expected normalized email, got %q err=%v", got, err)
	}
	for _, bad := range []string{
		"",
		"not-an-email",
		"Name <user@example.com>",
		"user@localhost",
		"user@.example.com",
		"user@example..com",
		"user@example.com\r\nBcc: evil@example.com",
		strings.Repeat("a", 250) + "@example.com",
	} {
		if _, err := NormalizeEmail(bad); !errors.Is(err, ErrInvalidEmail) {
			t.Fatalf("expected ErrInvalidEmail for %q, got %v", bad, err)
		}
	}
}

func TestSMTPMailerHelpers(t *testing.T) {
	if m := NewSMTPMailer(SMTPConfig{}); m != nil {
		t.Fatalf("expected nil mailer when host is empty, got %+v", m)
	}
	m := NewSMTPMailer(SMTPConfig{
		Host:          "smtp.example.com",
		Username:      "alerts@blissatelier.com",
		Password:      "secret",
		PublicSiteURL: "https://bliss.example.com/",
	})
	if m == nil || m.cfg.Port != 587 || m.cfg.From != "alerts@blissatelier.com" || m.PublicSiteURL() != "https://bliss.example.com" {
		t.Fatalf("unexpected mailer defaults: %+v", m)
	}
	msg := string(buildRestockMessage(
		"alerts@blissatelier.com",
		"buyer@example.com",
		"Oud\r\nBcc: injected@example.com",
		"https://bliss.example.com/products/oud",
		"https://bliss.example.com/api/alerts/restock/unsubscribe?id=sub_1&token=abc",
	))
	if strings.Contains(msg, "\r\nBcc:") {
		t.Fatalf("header injection not sanitized: %s", msg)
	}
	if !strings.Contains(msg, "Shop now: https://bliss.example.com/products/oud") {
		t.Fatalf("expected product URL in body: %s", msg)
	}
	if !strings.Contains(msg, "List-Unsubscribe: <https://bliss.example.com/api/alerts/restock/unsubscribe?id=sub_1&token=abc>") {
		t.Fatalf("expected List-Unsubscribe header: %s", msg)
	}
	if !strings.Contains(msg, "List-Unsubscribe-Post: List-Unsubscribe=One-Click") {
		t.Fatalf("expected List-Unsubscribe-Post header: %s", msg)
	}
	if !strings.Contains(msg, "Cancel restock alerts for this fragrance: https://bliss.example.com/api/alerts/restock/unsubscribe?id=sub_1&token=abc") {
		t.Fatalf("expected unsubscribe link in body: %s", msg)
	}
}

func TestUnsubscribeTokenHelpers(t *testing.T) {
	secret := DeriveTokenSecret("", "postgres://user:pass@localhost/db")
	if secret == "" {
		t.Fatal("expected derived token secret")
	}
	explicit := DeriveTokenSecret("custom-secret", "ignored")
	if explicit != "custom-secret" {
		t.Fatalf("expected explicit secret, got %q", explicit)
	}
	tok := UnsubscribeToken(secret, "sub_1", "p1", "Guest@Example.com")
	if tok == "" {
		t.Fatal("expected non-empty token")
	}
	if !VerifyUnsubscribeToken(secret, "sub_1", "p1", "guest@example.com", tok) {
		t.Fatal("expected valid token verification")
	}
	if VerifyUnsubscribeToken(secret, "sub_1", "p1", "other@example.com", tok) {
		t.Fatal("expected token verification to fail for different email")
	}
	if VerifyUnsubscribeToken(secret, "sub_1", "p2", "guest@example.com", tok) {
		t.Fatal("expected token verification to fail for different product")
	}
	unsubURL := BuildUnsubscribeURL("https://bliss.example.com/", secret, "sub_1", "p1", "guest@example.com")
	if !strings.HasPrefix(unsubURL, "https://bliss.example.com/api/alerts/restock/unsubscribe?") || !strings.Contains(unsubURL, "id=sub_1") {
		t.Fatalf("unexpected unsubscribe URL: %q", unsubURL)
	}
}

func TestSMTPMailer_FailClosedWithoutSTARTTLS(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	go func() {
		conn, acceptErr := ln.Accept()
		if acceptErr != nil {
			return
		}
		defer conn.Close()
		_, _ = conn.Write([]byte("220 plain.example.com ESMTP\r\n"))
		buf := make([]byte, 512)
		_, _ = conn.Read(buf)
		_, _ = conn.Write([]byte("250-plain.example.com\r\n250 PIPELINING\r\n"))
		_, _ = conn.Read(buf)
	}()

	host, portStr, _ := net.SplitHostPort(ln.Addr().String())
	port, _ := strconv.Atoi(portStr)
	m := NewSMTPMailer(SMTPConfig{Host: host, Port: port, From: "alerts@blissatelier.com"})
	m.timeout = 2 * time.Second
	if err := m.SendRestockAlert(context.Background(), "buyer@example.com", "Oud Royale", "https://bliss.example.com/products/oud", "https://bliss.example.com/api/alerts/restock/unsubscribe?id=sub_1&token=tok"); err == nil || !strings.Contains(err.Error(), "STARTTLS") {
		t.Fatalf("expected STARTTLS required error, got %v", err)
	}
}

func TestSMTPMailer_BoundedTimeoutOnStalledServer(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	accepted := make(chan net.Conn, 1)
	go func() {
		conn, acceptErr := ln.Accept()
		if acceptErr == nil {
			accepted <- conn
		}
	}()

	host, portStr, _ := net.SplitHostPort(ln.Addr().String())
	port, _ := strconv.Atoi(portStr)
	m := NewSMTPMailer(SMTPConfig{
		Host: host,
		Port: port,
		From: "alerts@blissatelier.com",
	})
	m.timeout = 150 * time.Millisecond

	start := time.Now()
	sendErr := m.SendRestockAlert(context.Background(), "buyer@example.com", "Oud Royale", "", "")
	elapsed := time.Since(start)
	select {
	case c := <-accepted:
		_ = c.Close()
	default:
	}
	if sendErr == nil {
		t.Fatal("expected error against stalled SMTP server")
	}
	if elapsed > 2*time.Second {
		t.Fatalf("expected bounded SMTP timeout, took %v", elapsed)
	}
}

func TestAlertsStoreLifecycle(t *testing.T) {
	dsn := os.Getenv("GO_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("GO_TEST_DATABASE_URL not set; skipping database alerts test")
	}
	u, err := url.Parse(dsn)
	if err != nil || u.Hostname() != "127.0.0.1" || u.Path != "/bliss_foundation_test" {
		t.Fatal("refusing non-test database")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	if _, err := pool.Exec(ctx, "DROP SCHEMA public CASCADE; CREATE SCHEMA public"); err != nil {
		t.Fatal(err)
	}
	if _, err := migration.Run(ctx, pool, "init", 30*time.Second); err != nil {
		t.Fatalf("migration init failed: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO public.app_user (id, google_sub, email, name, role) VALUES ('usr-alert-1', 'sub-alert-1', 'shopper@example.com', 'Shopper One', 'customer')`); err != nil {
		t.Fatal(err)
	}

	store := NewStore(pool)

	sub, created, err := store.Subscribe(ctx, "p1", "", "Shopper@Example.com")
	if err != nil || !created || sub.Email != "shopper@example.com" {
		t.Fatalf("guest subscribe failed: sub=%+v created=%v err=%v", sub, created, err)
	}

	linked, created2, err := store.Subscribe(ctx, "p1", "usr-alert-1", "shopper@example.com")
	if err != nil || created2 || linked.UserID != "usr-alert-1" || linked.ID != sub.ID {
		t.Fatalf("expected idempotent link to user: sub=%+v created=%v err=%v", linked, created2, err)
	}

	guestRepeat, guestRepeatCreated, err := store.Subscribe(ctx, "p1", "", "shopper@example.com")
	if err != nil || guestRepeatCreated || guestRepeat.UserID != "" {
		t.Fatalf("expected guest duplicate not to leak user_id: sub=%+v created=%v err=%v", guestRepeat, guestRepeatCreated, err)
	}

	if _, _, err := store.Subscribe(ctx, "does-not-exist", "usr-alert-1", "shopper@example.com"); !errors.Is(err, ErrProductNotFound) {
		t.Fatalf("expected ErrProductNotFound, got %v", err)
	}

	if _, err := pool.Exec(ctx, `UPDATE public.stock_control SET authority='replacement', reconciled_until=now()+interval '1 hour'; UPDATE public.catalog_product SET stock=5, opened=true WHERE id='p2'`); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.Subscribe(ctx, "p2", "usr-alert-1", "shopper@example.com"); !errors.Is(err, ErrProductAlreadyAvailable) {
		t.Fatalf("expected ErrProductAlreadyAvailable for in-stock p2, got %v", err)
	}

	list, err := store.ListAccountAlerts(ctx, "usr-alert-1")
	if err != nil || len(list.Subscriptions) != 1 || list.UnreadCount != 0 {
		t.Fatalf("unexpected initial account alerts: %+v err=%v", list, err)
	}

	guestSub, guestCreated, err := store.Subscribe(ctx, "p1", "", "guest.only@example.com")
	if err != nil || !guestCreated {
		t.Fatalf("guest-only subscribe failed: sub=%+v created=%v err=%v", guestSub, guestCreated, err)
	}

	notified, err := store.DispatchSignedInRestock(ctx, "p1", "Oud Royale", "oud-royale")
	if err != nil || len(notified) != 1 || notified[0].Email != "shopper@example.com" || notified[0].UserID != "usr-alert-1" {
		t.Fatalf("unexpected DispatchSignedInRestock result: %+v err=%v", notified, err)
	}

	guests, err := store.ListActiveGuestSubscribers(ctx, "p1")
	if err != nil || len(guests) != 1 || guests[0].Email != "guest.only@example.com" {
		t.Fatalf("expected guest subscription to remain active pending email delivery, got %+v err=%v", guests, err)
	}
	if err := store.MarkSubscriptionNotified(ctx, guests[0].SubscriptionID); err != nil {
		t.Fatalf("MarkSubscriptionNotified failed: %v", err)
	}
	guestsAfter, err := store.ListActiveGuestSubscribers(ctx, "p1")
	if err != nil || len(guestsAfter) != 0 {
		t.Fatalf("expected 0 active guests after marking notified, got %+v err=%v", guestsAfter, err)
	}

	listAfter, err := store.ListAccountAlerts(ctx, "usr-alert-1")
	if err != nil || len(listAfter.Subscriptions) != 0 || len(listAfter.Notifications) != 1 || listAfter.UnreadCount != 1 {
		t.Fatalf("unexpected post-dispatch alerts: %+v err=%v", listAfter, err)
	}

	marked, err := store.MarkNotificationRead(ctx, "usr-alert-1", listAfter.Notifications[0].ID)
	if err != nil || !marked {
		t.Fatalf("expected MarkNotificationRead=true, got %v err=%v", marked, err)
	}
	listRead, err := store.ListAccountAlerts(ctx, "usr-alert-1")
	if err != nil || listRead.UnreadCount != 0 {
		t.Fatalf("expected 0 unread after mark read, got %+v err=%v", listRead, err)
	}

	if _, _, err := store.Subscribe(ctx, "p3", "usr-alert-1", "shopper@example.com"); err != nil {
		t.Fatalf("subscribe p3 failed: %v", err)
	}
	removed, err := store.Unsubscribe(ctx, "usr-alert-1", "p3")
	if err != nil || !removed {
		t.Fatalf("expected Unsubscribe=true, got %v err=%v", removed, err)
	}

	tokenSecret := DeriveTokenSecret("test-secret", "")
	cancelGuestSub, cancelCreated, err := store.Subscribe(ctx, "p3", "", "cancel.me@example.com")
	if err != nil || !cancelCreated {
		t.Fatalf("guest subscribe for cancel failed: sub=%+v created=%v err=%v", cancelGuestSub, cancelCreated, err)
	}
	if _, err := store.UnsubscribeByToken(ctx, cancelGuestSub.ID, "wrong-token", tokenSecret); !errors.Is(err, ErrInvalidUnsubscribeToken) {
		t.Fatalf("expected ErrInvalidUnsubscribeToken, got %v", err)
	}
	validToken := UnsubscribeToken(tokenSecret, cancelGuestSub.ID, cancelGuestSub.ProductID, cancelGuestSub.Email)
	productName, activeBefore, err := store.VerifyUnsubscribeLink(ctx, cancelGuestSub.ID, validToken, tokenSecret)
	if err != nil || !activeBefore || productName == "" {
		t.Fatalf("expected VerifyUnsubscribeLink active=true, got name=%q active=%v err=%v", productName, activeBefore, err)
	}
	if _, _, err := store.VerifyUnsubscribeLink(ctx, cancelGuestSub.ID, "wrong-token", tokenSecret); !errors.Is(err, ErrInvalidUnsubscribeToken) {
		t.Fatalf("expected VerifyUnsubscribeLink ErrInvalidUnsubscribeToken, got %v", err)
	}
	cancelled, err := store.UnsubscribeByToken(ctx, cancelGuestSub.ID, validToken, tokenSecret)
	if err != nil || !cancelled {
		t.Fatalf("expected guest UnsubscribeByToken=true, got %v err=%v", cancelled, err)
	}
	_, activeAfter, err := store.VerifyUnsubscribeLink(ctx, cancelGuestSub.ID, validToken, tokenSecret)
	if err != nil || activeAfter {
		t.Fatalf("expected VerifyUnsubscribeLink active=false after cancel, got active=%v err=%v", activeAfter, err)
	}
	cancelledAgain, err := store.UnsubscribeByToken(ctx, cancelGuestSub.ID, validToken, tokenSecret)
	if err != nil || cancelledAgain {
		t.Fatalf("expected second UnsubscribeByToken=false without error, got %v err=%v", cancelledAgain, err)
	}

	raceGuestSub, raceCreated, err := store.Subscribe(ctx, "p3", "", "race.guest@example.com")
	if err != nil || !raceCreated || raceGuestSub.ID == "" {
		t.Fatalf("guest subscribe for race test failed: sub=%+v created=%v err=%v", raceGuestSub, raceCreated, err)
	}
	raceDup, raceDupCreated, err := store.Subscribe(ctx, "p3", "", "race.guest@example.com")
	if err != nil || raceDupCreated || raceDup.ID != raceGuestSub.ID {
		t.Fatalf("expected idempotent guest duplicate, got sub=%+v created=%v err=%v", raceDup, raceDupCreated, err)
	}
	if _, err := pool.Exec(ctx, `UPDATE public.catalog_product SET stock=5, opened=true WHERE id='p3'`); err != nil {
		t.Fatal(err)
	}

	singleCfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	singleCfg.MaxConns = 1
	singlePool, err := pgxpool.NewWithConfig(ctx, singleCfg)
	if err != nil {
		t.Fatal(err)
	}
	defer singlePool.Close()
	singleStore := NewStore(singlePool)

	failMailer := &recordingSlowMailer{failNext: true}
	notifiedOnFail, sentOnFail, err := singleStore.ProcessProductRestock(ctx, failMailer, "https://bliss.example.com", tokenSecret, "p3", "Perfume Three", "perfume-three")
	if err != nil || notifiedOnFail != 0 || sentOnFail != 0 {
		t.Fatalf("expected failed SMTP send to release claim, got notified=%d sent=%d err=%v", notifiedOnFail, sentOnFail, err)
	}
	stillActive, err := singleStore.ListActiveGuestSubscribers(ctx, "p3")
	if err != nil || len(stillActive) != 1 || stillActive[0].SubscriptionID != raceGuestSub.ID {
		t.Fatalf("expected guest subscription active after SMTP failure, got %+v err=%v", stillActive, err)
	}

	crashedClaims, err := singleStore.ClaimEmailRestock(ctx, "p3", 50*time.Millisecond)
	if err != nil || len(crashedClaims) != 1 {
		t.Fatalf("expected claimable guest subscription, got %+v err=%v", crashedClaims, err)
	}
	time.Sleep(80 * time.Millisecond)
	recoveredClaims, err := singleStore.ClaimEmailRestock(ctx, "p3", time.Minute)
	if err != nil || len(recoveredClaims) != 1 || recoveredClaims[0].ClaimToken == crashedClaims[0].ClaimToken {
		t.Fatalf("expected expired claim to be recoverable with new token, got %+v err=%v", recoveredClaims, err)
	}
	raceUnsubTok := UnsubscribeToken(tokenSecret, raceGuestSub.ID, raceGuestSub.ProductID, raceGuestSub.Email)
	if _, _, err := singleStore.VerifyUnsubscribeLink(ctx, raceGuestSub.ID, raceUnsubTok, tokenSecret); err != nil {
		t.Fatalf("verify link during claim failed: %v", err)
	}
	if err := singleStore.ReleaseEmailClaim(ctx, raceGuestSub.ID, crashedClaims[0].ClaimToken); err != nil {
		t.Fatalf("stale release should not error: %v", err)
	}
	var currentToken *string
	if err := singlePool.QueryRow(ctx, `SELECT claim_token FROM public.restock_subscription WHERE id = $1`, raceGuestSub.ID).Scan(&currentToken); err != nil || currentToken == nil || *currentToken != recoveredClaims[0].ClaimToken {
		t.Fatalf("stale claim release overwrote active owner token: got=%v want=%q err=%v", currentToken, recoveredClaims[0].ClaimToken, err)
	}
	if err := singleStore.ReleaseEmailClaim(ctx, raceGuestSub.ID, recoveredClaims[0].ClaimToken); err != nil {
		t.Fatalf("release recovered claim failed: %v", err)
	}

	if _, err := singlePool.Exec(ctx, `UPDATE public.restock_subscription SET status='notified', claim_token=NULL, claimed_until=NULL WHERE id=$1`, raceGuestSub.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := singlePool.Exec(ctx, `UPDATE public.catalog_product SET stock=0 WHERE id='p3'`); err != nil {
		t.Fatal(err)
	}
	cancelMidFlightSub, cancelMidCreated, err := singleStore.Subscribe(ctx, "p3", "", "cancel.inflight@example.com")
	if err != nil || !cancelMidCreated {
		t.Fatalf("subscribe cancel.inflight failed: %v", err)
	}
	if _, err := singlePool.Exec(ctx, `UPDATE public.catalog_product SET stock=5 WHERE id='p3'`); err != nil {
		t.Fatal(err)
	}
	midFlightTok := UnsubscribeToken(tokenSecret, cancelMidFlightSub.ID, cancelMidFlightSub.ProductID, cancelMidFlightSub.Email)
	midMailer := &recordingSlowMailer{
		started: make(chan struct{}, 2),
		release: make(chan struct{}),
	}
	var wgMid sync.WaitGroup
	wgMid.Add(1)
	go func() {
		defer wgMid.Done()
		_, _, _ = singleStore.ProcessProductRestock(ctx, midMailer, "https://bliss.example.com", tokenSecret, "p3", "Perfume Three", "perfume-three")
	}()
	select {
	case <-midMailer.started:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for in-flight send")
	}
	cancelledMid, err := singleStore.UnsubscribeByToken(ctx, cancelMidFlightSub.ID, midFlightTok, tokenSecret)
	close(midMailer.release)
	wgMid.Wait()
	if err != nil || !cancelledMid {
		t.Fatalf("expected cancellation during in-flight SMTP to succeed, got cancelled=%v err=%v", cancelledMid, err)
	}
	var midStatus string
	if err := singlePool.QueryRow(ctx, `SELECT status FROM public.restock_subscription WHERE id = $1`, cancelMidFlightSub.ID).Scan(&midStatus); err != nil || midStatus != "cancelled" {
		t.Fatalf("expected in-flight cancelled row to remain cancelled, got status=%q err=%v", midStatus, err)
	}

	if _, err := singlePool.Exec(ctx, `UPDATE public.catalog_product SET stock=0 WHERE id='p3'`); err != nil {
		t.Fatal(err)
	}
	race2Sub, race2Created, err := singleStore.Subscribe(ctx, "p3", "", "race2.guest@example.com")
	if err != nil || !race2Created {
		t.Fatalf("subscribe race2 failed: %v", err)
	}
	if _, err := singlePool.Exec(ctx, `UPDATE public.catalog_product SET stock=5 WHERE id='p3'`); err != nil {
		t.Fatal(err)
	}
	slowMailer := &recordingSlowMailer{
		started: make(chan struct{}, 2),
		release: make(chan struct{}),
	}
	var wg sync.WaitGroup
	wg.Add(2)
	for i := 0; i < 2; i++ {
		go func() {
			defer wg.Done()
			_, _, _ = singleStore.ProcessProductRestock(ctx, slowMailer, "https://bliss.example.com", tokenSecret, "p3", "Perfume Three", "perfume-three")
		}()
	}

	select {
	case <-slowMailer.started:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for slow SMTP send to start")
	}

	pingCtx, pingCancel := context.WithTimeout(ctx, 500*time.Millisecond)
	var one int
	pingErr := singlePool.QueryRow(pingCtx, "SELECT 1").Scan(&one)
	pingCancel()
	close(slowMailer.release)
	wg.Wait()

	if pingErr != nil || one != 1 {
		t.Fatalf("expected single-connection DB pool to remain available during slow SMTP send, got one=%d err=%v", one, pingErr)
	}
	if got := slowMailer.sendCount.Load(); got != 1 {
		t.Fatalf("expected concurrent ProcessProductRestock to send exactly 1 guest email, got %d", got)
	}
	if slowMailer.lastUnsubURL == "" || !strings.Contains(slowMailer.lastUnsubURL, race2Sub.ID) {
		t.Fatalf("expected unsubscribe URL in sent guest email, got %q", slowMailer.lastUnsubURL)
	}

	if _, err := singlePool.Exec(ctx, `UPDATE public.catalog_product SET stock=0 WHERE id='p3'`); err != nil {
		t.Fatal(err)
	}
	signedInRetrySub, signedInCreated, err := singleStore.Subscribe(ctx, "p3", "usr-alert-1", "shopper@example.com")
	if err != nil || !signedInCreated || signedInRetrySub.ID == "" {
		t.Fatalf("signed-in subscribe for retry test failed: %v", err)
	}
	if _, err := singlePool.Exec(ctx, `UPDATE public.catalog_product SET stock=5 WHERE id='p3'`); err != nil {
		t.Fatal(err)
	}
	var beforeNotifs int
	if err := singlePool.QueryRow(ctx, `SELECT count(*) FROM public.customer_notification WHERE user_id = 'usr-alert-1' AND product_id = 'p3'`).Scan(&beforeNotifs); err != nil {
		t.Fatal(err)
	}
	_, _, _ = singleStore.ProcessProductRestock(ctx, &recordingSlowMailer{failNext: true}, "https://bliss.example.com", tokenSecret, "p3", "Perfume Three", "perfume-three")
	okSignedInMailer := &recordingSlowMailer{}
	_, sentSignedIn, err := singleStore.ProcessProductRestock(ctx, okSignedInMailer, "https://bliss.example.com", tokenSecret, "p3", "Perfume Three", "perfume-three")
	if err != nil || sentSignedIn != 1 || okSignedInMailer.sendCount.Load() != 1 {
		t.Fatalf("expected failed signed-in email to retry independently, got sent=%d count=%d err=%v", sentSignedIn, okSignedInMailer.sendCount.Load(), err)
	}
	var afterNotifs int
	if err := singlePool.QueryRow(ctx, `SELECT count(*) FROM public.customer_notification WHERE user_id = 'usr-alert-1' AND product_id = 'p3'`).Scan(&afterNotifs); err != nil {
		t.Fatal(err)
	}
	if afterNotifs != beforeNotifs+1 {
		t.Fatalf("expected exactly 1 in-app notification across email retry, got before=%d after=%d", beforeNotifs, afterNotifs)
	}
}

type recordingSlowMailer struct {
	failNext     bool
	started      chan struct{}
	release      chan struct{}
	sendCount    atomic.Int32
	mu           sync.Mutex
	lastUnsubURL string
}

func (m *recordingSlowMailer) SendRestockAlert(_ context.Context, _, _, _, unsubscribeURL string) error {
	if m.failNext {
		return errors.New("smtp transient failure")
	}
	if m.started != nil {
		m.started <- struct{}{}
	}
	if m.release != nil {
		<-m.release
	}
	m.sendCount.Add(1)
	m.mu.Lock()
	m.lastUnsubURL = unsubscribeURL
	m.mu.Unlock()
	return nil
}
