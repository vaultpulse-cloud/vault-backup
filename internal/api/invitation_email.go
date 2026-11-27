package api

import (
	"crypto/sha256"
	"crypto/tls"
	"errors"
	"fmt"
	"log"
	"mime"
	"net"
	"net/mail"
	"net/smtp"
	"net/url"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/kamilczarnecki/cloudbackup/internal/models"
	"gorm.io/gorm"
)

type invitationClaims struct {
	MemberID string `json:"member_id"`
	jwt.RegisteredClaims
}

func (s *Server) invitationSigningKey() []byte {
	key := sha256.Sum256([]byte("vaultpulse-invitation:" + s.cfg.JWTSecret))
	return key[:]
}

func (s *Server) invitationToken(member *models.OrgMember) (string, error) {
	return jwt.NewWithClaims(jwt.SigningMethodHS256, invitationClaims{
		MemberID: member.ID,
		RegisteredClaims: jwt.RegisteredClaims{
			Subject: member.UserID, Audience: jwt.ClaimStrings{"vaultpulse-invitation"},
			IssuedAt: jwt.NewNumericDate(time.Now()), ExpiresAt: jwt.NewNumericDate(time.Now().Add(7 * 24 * time.Hour)),
		},
	}).SignedString(s.invitationSigningKey())
}

func (s *Server) validateInvitation(db *gorm.DB, token, userID string) error {
	claims := &invitationClaims{}
	parsed, err := jwt.ParseWithClaims(token, claims, func(*jwt.Token) (any, error) {
		return s.invitationSigningKey(), nil
	}, jwt.WithValidMethods([]string{"HS256"}), jwt.WithAudience("vaultpulse-invitation"), jwt.WithExpirationRequired())
	if err != nil || !parsed.Valid || claims.Subject != userID || claims.MemberID == "" {
		return errors.New("invalid or expired invitation")
	}
	var count int64
	if err := db.Model(&models.OrgMember{}).
		Where("id = ? AND user_id = ? AND status = ?", claims.MemberID, userID, models.MemberStatusPending).
		Count(&count).Error; err != nil {
		return err
	}
	if count != 1 {
		return errors.New("invitation is no longer pending")
	}
	return nil
}

func (s *Server) sendInvitationEmail(org *models.Organization, member *models.OrgMember, email string) error {
	token, err := s.invitationToken(member)
	if err != nil {
		return fmt.Errorf("create invitation link: %w", err)
	}
	target, err := url.Parse(s.cfg.FrontendURL)
	if err != nil || (target.Scheme != "https" && target.Scheme != "http") || target.Host == "" {
		return errors.New("invalid frontend URL for invitation")
	}
	// Keep the claim token out of request logs and referrer headers.
	target.Fragment, target.RawFragment = "", ""
	invitationURL := target.String() + "#" + url.Values{"invitation": {token}, "email": {email}}.Encode()
	from := mail.Address{Name: "Vault Backup", Address: s.cfg.ContactFromEmail}
	to := mail.Address{Address: email}
	subject := mime.QEncoding.Encode("UTF-8", "You are invited to "+sanitizeHeaderValue(org.Name)+" on Vault Backup")
	body := fmt.Sprintf(
		"You have been invited to join %s on Vault Backup as %s.\n\nOpen the link below to create your account, or sign in with your existing account using %s:\n\n%s\n\nThis signup link expires in 7 days. If it expires, ask your organization administrator to resend the invitation.\n\nIf you were not expecting this invitation, you can ignore this email.\n\nVault Backup\n",
		org.Name, member.Role, email, invitationURL,
	)
	message := fmt.Sprintf("From: %s\r\nTo: %s\r\nSubject: %s\r\nMIME-Version: 1.0\r\nContent-Type: text/plain; charset=UTF-8\r\n\r\n%s",
		from.String(), to.String(), subject, strings.ReplaceAll(body, "\n", "\r\n"))
	return s.sendEmail(from.Address, to.Address, []byte(message))
}

func (s *Server) sendEmail(from, to string, message []byte) error {
	if s.cfg.SMTPHost == "" {
		return errors.New("SMTP email delivery is not configured")
	}
	for _, address := range []string{from, to} {
		parsed, err := mail.ParseAddress(address)
		if err != nil || parsed.Address != address {
			return errors.New("invalid sender or recipient email address")
		}
	}
	addr := net.JoinHostPort(s.cfg.SMTPHost, s.cfg.SMTPPort)
	conn, err := net.DialTimeout("tcp", addr, 10*time.Second)
	if err != nil {
		return fmt.Errorf("connect to SMTP: %w", err)
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(30 * time.Second)); err != nil {
		return err
	}
	client, err := smtp.NewClient(conn, s.cfg.SMTPHost)
	if err != nil {
		return err
	}
	defer client.Close()
	if ok, _ := client.Extension("STARTTLS"); ok {
		if err := client.StartTLS(&tls.Config{ServerName: s.cfg.SMTPHost, MinVersion: tls.VersionTLS12}); err != nil {
			return fmt.Errorf("SMTP TLS: %w", err)
		}
	} else if s.cfg.SMTPUsername != "" || s.cfg.SMTPPassword != "" {
		return errors.New("authenticated SMTP requires STARTTLS")
	}
	if s.cfg.SMTPUsername != "" || s.cfg.SMTPPassword != "" {
		if err := client.Auth(smtp.PlainAuth("", s.cfg.SMTPUsername, s.cfg.SMTPPassword, s.cfg.SMTPHost)); err != nil {
			return fmt.Errorf("SMTP authentication: %w", err)
		}
	}
	if err := client.Mail(from); err != nil {
		return fmt.Errorf("SMTP sender rejected: %w", err)
	}
	if err := client.Rcpt(to); err != nil {
		return fmt.Errorf("SMTP recipient rejected: %w", err)
	}
	writer, err := client.Data()
	if err != nil {
		return err
	}
	if _, err := writer.Write(message); err != nil {
		writer.Close()
		return err
	}
	if err := writer.Close(); err != nil {
		return fmt.Errorf("SMTP message rejected: %w", err)
	}
	// DATA acceptance confirms submission; QUIT failure must not invite duplicates.
	if err := client.Quit(); err != nil {
		log.Printf("SMTP session close failed after message acceptance: %v", err)
		return nil
	}
	return nil
}
