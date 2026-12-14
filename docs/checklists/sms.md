# Checklist: SMS

For consent captured or confirmed by SMS. SMS is too short to carry a full notice, so the notice sits behind a link. References as in web.md. "(practice)" marks good practice, not law.

## Must show

- [ ] A link to the full notice in the message that asks for consent (s.5(1); R.3(1))
- [ ] The fiduciary name in the message text (practice)
- [ ] What is being asked, in few words, per purpose (s.6(1))
- [ ] A reply keyword or link for accept, and one for decline, equally easy (s.6(1); practice)
- [ ] Language matching the person's choice (s.5(3), s.6(3))
- [ ] How to withdraw in every confirmation, for example a keyword or link (s.6(4); R.3(1)(b))
- [ ] A confirmation message after every consent, change or withdrawal (BRD 4.1.1)
- [ ] The full link, not a shortened one (practice)

## Must not do

- [ ] Treat a reply to an unrelated message as consent (s.6(1))
- [ ] Treat no reply as consent (s.6(1))
- [ ] Ask for several purposes with one keyword (s.6(1); BRD 4.1.1)
- [ ] Put the accept keyword in the message and hide decline (practice)
- [ ] Use the link to a page that pre-ticks choices (s.6(1))
- [ ] Use shortened or masked links that hide the destination (practice)
- [ ] Make "STOP" apply to one purpose only while implying it ends everything, or the reverse (practice)
- [ ] Send promotional SMS under a declined or withdrawn purpose (s.6(1), s.6(6))
- [ ] Exceed the length budget in backend/content/check.py for the language (practice)

## Record

- [ ] Phone number or pseudonym (BRD 4.1.1)
- [ ] Channel label: sms (CAP-6)
- [ ] Message ID and delivery status of the request (s.6(10))
- [ ] Notice version and language of the linked notice (s.5(1), s.6(10))
- [ ] Purpose ID and the keyword or link action that was used (BRD 4.1.1)
- [ ] Timestamp in UTC of the reply or click (BRD 4.1.1)
- [ ] Withdrawal keyword received and the confirmation sent (s.6(4); BRD 4.1.5)
- [ ] Sender ID and registered template ID used (practice)
