package email

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"html"
	"strings"
)

func AssistantDisplayName(id string) string {
	switch strings.ToLower(strings.TrimSpace(id)) {
	case "chatgpt":
		return "ChatGPT"
	case "claude":
		return "Claude"
	case "grok":
		return "Grok"
	case "dot":
		return "Dot"
	default:
		return ""
	}
}

func appBaseURL(appOrigin string) string {
	base := strings.TrimRight(strings.TrimSpace(appOrigin), "/")
	if base == "" {
		base = DefaultAppURL
	}
	return base
}

func appAgentsURL(appOrigin string) string {
	return appBaseURL(appOrigin) + "/app/agents"
}

func appMascotURL(appOrigin string) string {
	return appBaseURL(appOrigin) + "/email/agent-beta-mascot.png"
}

func shortEmailHash(normalizedEmail string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(strings.TrimSpace(normalizedEmail))))
	return hex.EncodeToString(sum[:8])
}

// WaitlistJoinedMessage builds the transactional confirmation email sent when
// a user joins the AI Agents private beta waitlist (or adds an email to an
// existing waitlist entry).
func WaitlistJoinedMessage(to, waitlistID, preferredAssistant, appOrigin string) Message {
	normalized, _ := NormalizeEmail(to)
	agentsURL := appAgentsURL(appOrigin)
	assistant := AssistantDisplayName(preferredAssistant)

	lead := "Your account is on the private beta waitlist for Loyal AI Agents. We'll email you here as soon as your access is unlocked."
	if assistant != "" {
		lead = fmt.Sprintf("Your account is on the private beta waitlist for Loyal AI Agents, with %s noted as your preferred assistant. We'll email you here as soon as your access is unlocked.", assistant)
	}
	secondary := "If you receive an invite code before then, you can redeem it anytime in Loyal."

	text := strings.Join([]string{
		"You're on the Loyal AI Agents waitlist.",
		"",
		lead,
		"",
		secondary,
		"Open AI Agents: " + agentsURL,
		"",
		"— Loyal",
	}, "\n")

	htmlBody := renderAgentBetaHTML(
		"You're on the waitlist",
		lead,
		secondary,
		"Open AI Agents",
		agentsURL,
		appMascotURL(appOrigin),
		fmt.Sprintf("Sent to %s because you joined the Loyal AI Agents waitlist.", normalized),
	)

	idempotencyKey := ""
	if strings.TrimSpace(waitlistID) != "" && normalized != "" {
		idempotencyKey = fmt.Sprintf("agent-beta-waitlist-joined:%s:%s", strings.TrimSpace(waitlistID), shortEmailHash(normalized))
	}

	return Message{
		To:             normalized,
		Subject:        "You're on the Loyal AI Agents waitlist",
		Text:           text,
		HTML:           htmlBody,
		IdempotencyKey: idempotencyKey,
	}
}

// WaitlistApprovedMessage builds the transactional email sent when an admin
// approves a waitlisted user or directly allowlists a user for AI Agents.
func WaitlistApprovedMessage(to, accessID, preferredAssistant, appOrigin string) Message {
	normalized, _ := NormalizeEmail(to)
	agentsURL := appAgentsURL(appOrigin)
	assistant := AssistantDisplayName(preferredAssistant)

	lead := "Your account has been approved for the Loyal AI Agents private beta. Open Loyal to connect your AI assistant and configure your smart account limits."
	if assistant != "" {
		lead = fmt.Sprintf("Your account has been approved for the Loyal AI Agents private beta. Open Loyal to connect %s and configure your smart account limits.", assistant)
	}
	secondary := "Connected assistants can monitor balances and act only within the spending rules and approvals you set."

	text := strings.Join([]string{
		"Your Loyal AI Agents access is ready.",
		"",
		lead,
		"",
		secondary,
		"",
		"Open AI Agents: " + agentsURL,
		"",
		"— Loyal",
	}, "\n")

	htmlBody := renderAgentBetaHTML(
		"Your AI Agents access is ready",
		lead,
		secondary,
		"Open AI Agents",
		agentsURL,
		appMascotURL(appOrigin),
		fmt.Sprintf("Sent to %s because your Loyal account was approved for the AI Agents private beta.", normalized),
	)

	idempotencyKey := ""
	if strings.TrimSpace(accessID) != "" && normalized != "" {
		idempotencyKey = fmt.Sprintf("agent-beta-approved:%s:%s", strings.TrimSpace(accessID), shortEmailHash(normalized))
	}

	return Message{
		To:             normalized,
		Subject:        "Your Loyal AI Agents access is ready",
		Text:           text,
		HTML:           htmlBody,
		IdempotencyKey: idempotencyKey,
	}
}

func renderAgentBetaHTML(heading, lead, secondary, ctaLabel, ctaURL, mascotURL, footer string) string {
	escHeading := html.EscapeString(heading)
	escLead := html.EscapeString(lead)
	escSecondary := html.EscapeString(secondary)
	escCTALabel := html.EscapeString(ctaLabel)
	escCTAURL := html.EscapeString(ctaURL)
	escMascotURL := html.EscapeString(mascotURL)
	escFooter := html.EscapeString(footer)

	return fmt.Sprintf(`<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<meta name="color-scheme" content="light dark">
<meta name="supported-color-schemes" content="light dark">
<title>%s</title>
</head>
<body style="margin:0;padding:0;background-color:#f5f5f5;font-family:-apple-system,BlinkMacSystemFont,'Segoe UI',Roboto,Helvetica,Arial,sans-serif;color:#111111;">
<table role="presentation" width="100%%" cellspacing="0" cellpadding="0" border="0" style="background-color:#f5f5f5;padding:32px 16px;">
  <tr>
    <td align="center">
      <table role="presentation" width="100%%" cellspacing="0" cellpadding="0" border="0" style="max-width:560px;background-color:#ffffff;border:1px solid #e5e5e5;border-radius:20px;overflow:hidden;">
        <tr>
          <td style="padding:32px 32px 8px 32px;font-size:15px;font-weight:700;letter-spacing:-0.02em;color:#111111;">Loyal</td>
        </tr>
        <tr>
          <td style="padding:12px 32px 0 32px;font-size:26px;font-weight:700;line-height:1.22;letter-spacing:-0.02em;color:#111111;">%s</td>
        </tr>
        <tr>
          <td style="padding:16px 32px 0 32px;font-size:15px;line-height:1.55;color:#262626;">%s</td>
        </tr>
        <tr>
          <td style="padding:12px 32px 0 32px;font-size:15px;line-height:1.55;color:#525252;">%s</td>
        </tr>
        <tr>
          <td style="padding:0;">
            <table role="presentation" width="100%%" cellspacing="0" cellpadding="0" border="0">
              <tr>
                <td valign="bottom" style="padding:20px 12px 32px 32px;">
                  <a href="%s" style="display:inline-block;background-color:#F9363C;border:1px solid #F9363C;color:#ffffff;text-decoration:none;font-size:15px;font-weight:600;line-height:1;padding:14px 24px;border-radius:999px;white-space:nowrap;"><span style="color:#ffffff;">%s</span></a>
                </td>
                <td align="right" valign="bottom" width="154" style="padding:4px 0 0 0;line-height:0;font-size:0;">
                  <img src="%s" alt="" width="150" height="136" style="display:block;border:0;outline:none;text-decoration:none;width:150px;height:136px;max-width:150px;border-bottom-right-radius:19px;" />
                </td>
              </tr>
            </table>
          </td>
        </tr>
      </table>
      <table role="presentation" width="100%%" cellspacing="0" cellpadding="0" border="0" style="max-width:560px;">
        <tr>
          <td style="padding:16px 12px 0 12px;font-size:12px;line-height:1.5;color:#737373;text-align:center;">%s</td>
        </tr>
      </table>
    </td>
  </tr>
</table>
</body>
</html>`, escHeading, escHeading, escLead, escSecondary, escCTAURL, escCTALabel, escMascotURL, escFooter)
}
