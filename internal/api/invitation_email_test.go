package api

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/mail"
	"net/textproto"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/kamilczarnecki/cloudbackup/internal/auth"
	"github.com/kamilczarnecki/cloudbackup/internal/models"
	"golang.org/x/crypto/bcrypt"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func testSMTP(t *testing.T, reject bool) (string, string, <-chan string) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	messages := make(chan string, 10)
	done := make(chan struct{})
	t.Cleanup(func() { listener.Close(); <-done })
	go func() {
		defer close(done)
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			func() {
				defer conn.Close()
				conn.SetDeadline(time.Now().Add(5 * time.Second))
				reader := textproto.NewReader(bufio.NewReader(conn))
				fmt.Fprint(conn, "220 local test SMTP\r\n")
				for {
					line, err := reader.ReadLine()
					if err != nil {
						return
					}
					switch {
					case strings.HasPrefix(line, "EHLO"), strings.HasPrefix(line, "HELO"):
						fmt.Fprint(conn, "250 localhost\r\n")
					case strings.HasPrefix(line, "MAIL FROM"), strings.HasPrefix(line, "RCPT TO"):
						fmt.Fprint(conn, "250 OK\r\n")
					case line == "DATA":
						fmt.Fprint(conn, "354 Send message\r\n")
						message, err := reader.ReadDotBytes()
						if err != nil {
							return
						}
						messages <- string(message)
						if reject {
							fmt.Fprint(conn, "554 Message rejected: recipient not verified\r\n")
						} else {
							fmt.Fprint(conn, "250 Accepted\r\n")
						}
					case line == "QUIT":
						fmt.Fprint(conn, "221 Goodbye\r\n")
						return
					default:
						fmt.Fprint(conn, "500 Unexpected command\r\n")
					}
				}
			}()
		}
	}()
	host, port, _ := net.SplitHostPort(listener.Addr().String())
	return host, port, messages
}

func TestSMTPDelivery(t *testing.T) {
	for _, reject := range []bool{false, true} {
		t.Run(fmt.Sprint(reject), func(t *testing.T) {
			s := githubAuthTestServer()
			host, port, messages := testSMTP(t, reject)
			s.cfg.SMTPHost, s.cfg.SMTPPort, s.cfg.ContactFromEmail = host, port, "support@example.com"
			member := models.OrgMember{ID: "member", UserID: "user", Role: models.RoleViewer}
			err := s.sendInvitationEmail(&models.Organization{Name: "Test\r\nBcc: attacker@example.com"}, &member, "invited@example.com")
			if (err != nil) != reject {
				t.Fatalf("SMTP rejected=%v: %v", reject, err)
			}
			message := <-messages
			parsed, err := mail.ReadMessage(strings.NewReader(message))
			if err != nil {
				t.Fatal(err)
			}
			if parsed.Header.Get("Bcc") != "" || parsed.Header.Get("To") != "<invited@example.com>" {
				t.Fatalf("invalid message headers: %v", parsed.Header)
			}
			body, _ := io.ReadAll(parsed.Body)
			if !strings.Contains(string(body), "#email=invited%40example.com&invitation=") || !strings.Contains(string(body), "7 days") {
				t.Fatalf("invitation link missing: %s", body)
			}
		})
	}
}

func TestSMTPRequiresConfigurationAndSecureAuthentication(t *testing.T) {
	s := githubAuthTestServer()
	if err := s.sendEmail("support@example.com", "invited@example.com", []byte("test")); err == nil {
		t.Fatal("unconfigured mail service must fail")
	}
	host, port, _ := testSMTP(t, false)
	s.cfg.SMTPHost, s.cfg.SMTPPort = host, port
	if err := s.sendEmail("invalid", "invited@example.com", []byte("test")); err == nil {
		t.Fatal("invalid sender must fail before connecting")
	}
	s.cfg.SMTPUsername, s.cfg.SMTPPassword = "test-user", "test-password"
	if err := s.sendEmail("support@example.com", "invited@example.com", []byte("test")); err == nil || !strings.Contains(err.Error(), "STARTTLS") {
		t.Fatalf("must not send credentials over plaintext SMTP: %v", err)
	}
}

func TestPostgresInvitationDeliveryAndSignup(t *testing.T) {
	dsn := os.Getenv("VAULTPULSE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("VAULTPULSE_TEST_DATABASE_URL not set")
	}
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&models.User{}, &models.Organization{}, &models.OrgMember{}); err != nil {
		t.Fatal(err)
	}
	tx := db.Begin()
	defer tx.Rollback()
	s := githubAuthTestServer()
	s.db = tx
	host, port, messages := testSMTP(t, false)
	s.cfg.SMTPHost, s.cfg.SMTPPort, s.cfg.ContactFromEmail = host, port, "support@example.com"
	owner := models.User{ID: uuid.NewString(), Email: uuid.NewString() + "@example.com"}
	org := models.Organization{ID: uuid.NewString(), Name: "Invitation Test"}
	for _, model := range []any{&owner, &org, &models.OrgMember{ID: uuid.NewString(), UserID: owner.ID, OrgID: org.ID, Role: models.RoleOwner, Status: models.MemberStatusActive}} {
		if err := tx.Create(model).Error; err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 10; i++ {
		user := models.User{ID: uuid.NewString(), Email: uuid.NewString() + "@example.com"}
		if err := tx.Create(&user).Error; err != nil {
			t.Fatal(err)
		}
		member := models.OrgMember{ID: uuid.NewString(), UserID: user.ID, OrgID: org.ID, Role: models.RoleViewer, Status: models.MemberStatusActive}
		if err := tx.Create(&member).Error; err != nil {
			t.Fatal(err)
		}
	}
	request := func(body string, memberID string) *http.Request {
		r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
		ctx := context.WithValue(r.Context(), auth.UserContextKey, &owner)
		if memberID != "" {
			rctx := chi.NewRouteContext()
			rctx.URLParams.Add("id", memberID)
			ctx = context.WithValue(ctx, chi.RouteCtxKey, rctx)
		}
		return r.WithContext(ctx)
	}
	email := uuid.NewString() + "@example.com"
	w := httptest.NewRecorder()
	s.InviteMember(w, request(`{"email":"`+email+`","role":"viewer"}`, ""))
	if w.Code != http.StatusCreated {
		t.Fatalf("invite failed: %d %s", w.Code, w.Body)
	}
	var member models.OrgMember
	if err := json.Unmarshal(w.Body.Bytes(), &member); err != nil {
		t.Fatal(err)
	}
	message := <-messages
	var invitation string
	for _, line := range strings.Split(message, "\n") {
		if strings.HasPrefix(line, "https://") {
			target, _ := url.Parse(strings.TrimSpace(line))
			fragment, _ := url.ParseQuery(target.Fragment)
			invitation = fragment.Get("invitation")
		}
	}
	if err := s.validateInvitation(tx, invitation, member.UserID); err != nil {
		t.Fatalf("sent link not valid: %v", err)
	}
	if _, err := auth.ParseJWT(invitation, s.cfg.JWTSecret); err == nil {
		t.Fatal("invitation must not be usable as a session token")
	}
	w = httptest.NewRecorder()
	s.ResendInvite(w, request("", member.ID))
	if w.Code != http.StatusOK {
		t.Fatalf("resend: %s", w.Body)
	}
	<-messages
	claim := func(token string) *httptest.ResponseRecorder {
		body, _ := json.Marshal(RegisterRequest{Email: email, Password: "test-password", Name: "Invited", InvitationToken: token})
		response := httptest.NewRecorder()
		s.Register(response, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(string(body))))
		return response
	}
	if response := claim(""); response.Code != http.StatusConflict {
		t.Fatal("placeholder must not be claimed without email proof")
	}
	if response := claim(invitation + "tampered"); response.Code != http.StatusBadRequest {
		t.Fatal("tampered token must fail")
	}
	expired, _ := jwt.NewWithClaims(jwt.SigningMethodHS256, invitationClaims{
		MemberID: member.ID, RegisteredClaims: jwt.RegisteredClaims{Subject: member.UserID, Audience: jwt.ClaimStrings{"vaultpulse-invitation"}, ExpiresAt: jwt.NewNumericDate(time.Now().Add(-time.Minute))},
	}).SignedString(s.invitationSigningKey())
	if response := claim(expired); response.Code != http.StatusBadRequest {
		t.Fatal("expired token must fail")
	}
	if response := claim(invitation); response.Code != http.StatusCreated {
		t.Fatalf("invited signup failed: %d %s", response.Code, response.Body)
	}
	var user models.User
	tx.First(&user, "id = ?", member.UserID)
	if bcrypt.CompareHashAndPassword([]byte(user.PasswordHash), []byte("test-password")) != nil {
		t.Fatal("password not set on invited account")
	}
	tx.First(&member, "id = ?", member.ID)
	if member.Status != models.MemberStatusActive {
		t.Fatal("membership was not activated")
	}
	if err := s.validateInvitation(tx, invitation, member.UserID); err == nil {
		t.Fatal("claimed invitation must not be reusable")
	}
	w = httptest.NewRecorder()
	s.ResendInvite(w, request("", member.ID))
	if w.Code != http.StatusBadRequest {
		t.Fatal("active membership must not receive another invitation")
	}
	// Failed deliveries retain a pending membership that the UI can resend.
	failHost, failPort, failedMessages := testSMTP(t, true)
	s.cfg.SMTPHost, s.cfg.SMTPPort = failHost, failPort
	failedEmail := uuid.NewString() + "@example.com"
	w = httptest.NewRecorder()
	s.InviteMember(w, request(`{"email":"`+failedEmail+`"}`, ""))
	if w.Code != http.StatusBadGateway || !strings.Contains(w.Body.String(), "Invitation saved") {
		t.Fatalf("SMTP rejection must be explicit: %d %s", w.Code, w.Body)
	}
	<-failedMessages
	user = models.User{}
	if err := tx.First(&user, "email = ?", failedEmail).Error; err != nil {
		t.Fatal(err)
	}
	var pending models.OrgMember
	if err := tx.First(&pending, "user_id = ?", user.ID).Error; err != nil {
		t.Fatal("pending invitation must survive delivery failure")
	}
	before := *pending.InvitedAt
	w = httptest.NewRecorder()
	s.ResendInvite(w, request("", pending.ID))
	if w.Code != http.StatusBadGateway {
		t.Fatalf("failed resend must not report success: %s", w.Body)
	}
	<-failedMessages
	tx.First(&pending, "id = ?", pending.ID)
	if !pending.InvitedAt.Equal(before) {
		t.Fatal("failed resend must not advance invitation timestamp")
	}
	s.cfg.SMTPHost = ""
	w = httptest.NewRecorder()
	s.ResendInvite(w, request("", pending.ID))
	if w.Code != http.StatusServiceUnavailable {
		t.Fatal("missing SMTP must fail explicitly")
	}
	// Verified GitHub sign-in may claim an invitation-only placeholder,
	// while normal account collisions still require explicit linking.
	profile := githubLoginProfile{ID: int64(uuid.New().ID()), Login: "invited-github-user"}
	githubUser, err := s.resolveGitHubUser(profile, failedEmail, "")
	if err != nil || githubUser.ID != pending.UserID {
		t.Fatalf("GitHub invitation claim failed: %v", err)
	}
	saved := models.User{}
	if err := tx.First(&saved, "id = ?", pending.UserID).Error; err != nil || saved.GitHubID == nil {
		t.Fatalf("GitHub identity not attached to invited user: %v", err)
	}
}
