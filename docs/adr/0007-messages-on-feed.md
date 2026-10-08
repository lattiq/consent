# ADR 0007: Acknowledgements and reminders are message events on the feed

**Status:** Accepted  
**Date:** 2026-10-08  
**Related:** Operator: Capture, Data principal: Give and Withdraw, MAN-4, WDR-3

## Context

The PRD requires acknowledgements of choices and withdrawals and reminders before expiry, through the fiduciary's own SMS, email and WhatsApp providers. The build plan rules out webhooks and outbound delivery in v1.

## Decision

The engine writes a `message` event addressed to `messages.system`, with the text rendered at publish for the purpose and language (ADR-0006), the template name, the purpose and the event it acknowledges. The language is the triggering notice's; withdrawals, imports and reminders have no notice and use the principal's last notice language, else English. The link is the withdraw link of the latest notice covering the purpose, else `fiduciary.rights_link`. One message per consent event; the sender may coalesce several for one person. The message system reads them from the feed like any other event and delivers them. Message events sit on the principal's chain.

## Consequences

- Delivery, retries, provider choice and opt-outs are the fiduciary's; the system proves what was issued and when, which is what a dispute needs.
- A fiduciary that configures no `messages.system` writes no message events; nothing else changes.
- Rendered text is stored per event. It is the same published text for everyone in that language and purpose plus a date; message templates carry no display-time placeholders, so no name or contact detail enters the chain. The principal id on the event is a pseudonymous identifier the fiduciary can link to a person, and is personal data to that extent.
- The `withdrawal_effective` text says processing stops unless law requires it; the artefact carries the DEF-3 reason for the screen to show (WDR-3).

## Alternatives considered

- **Webhooks or direct SMS, email and WhatsApp delivery.** Ruled out for v1: it needs provider integrations, retries and opt-out handling that belong to the fiduciary.
- **Messages outside the chain.** The export could then not prove an acknowledgement was issued.
