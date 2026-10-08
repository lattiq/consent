package com.lattiq.consent;

import java.time.OffsetDateTime;
import java.util.ArrayList;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;

/**
 * Typed views of API objects. Each carries the full decoded object in {@code raw} for members
 * without an accessor.
 */
public final class Models {
    private Models() {}

    @SuppressWarnings("unchecked")
    private static Map<String, Object> obj(Object o) {
        return (Map<String, Object>) o;
    }

    @SuppressWarnings("unchecked")
    private static List<Map<String, Object>> objs(Object o) {
        return o == null ? List.of() : (List<Map<String, Object>>) o;
    }

    private static String str(Map<String, Object> m, String k) {
        return (String) m.get(k);
    }

    private static OffsetDateTime time(Map<String, Object> m, String k) {
        return m.get(k) == null ? null : OffsetDateTime.parse((String) m.get(k));
    }

    private static boolean bool(Map<String, Object> m, String k) {
        return Boolean.TRUE.equals(m.get(k));
    }

    /** The notice text a person saw, pinned by hash. */
    public record NoticeRef(String id, int version, String language, String hash, String privacyPolicyHash) {
        public NoticeRef(String id, int version, String language, String hash) {
            this(id, version, language, hash, null);
        }

        Map<String, Object> toMap() {
            Map<String, Object> m = new LinkedHashMap<>();
            m.put("id", id);
            m.put("version", version);
            m.put("language", language);
            m.put("hash", hash);
            if (privacyPolicyHash != null) {
                m.put("privacy_policy_hash", privacyPolicyHash);
            }
            return m;
        }

        static NoticeRef of(Map<String, Object> m) {
            return m == null ? null : new NoticeRef(str(m, "id"), ((Long) m.get("version")).intValue(),
                    str(m, "language"), str(m, "hash"), str(m, "privacy_policy_hash"));
        }
    }

    /** Who acted. {@code id} is required for guardians and operators. */
    public record Actor(String type, String id) {
        public static Actor principal() {
            return new Actor("principal", null);
        }

        public static Actor operator(String id) {
            return new Actor("operator", id);
        }

        public static Actor guardian(String id) {
            return new Actor("guardian", id);
        }

        Map<String, Object> toMap() {
            Map<String, Object> m = new LinkedHashMap<>();
            m.put("type", type);
            if (id != null) {
                m.put("id", id);
            }
            return m;
        }
    }

    /** One purpose decision. {@code choice} is "accept" or "decline". */
    public record Choice(String purpose, String choice, boolean preselected) {
        public Choice(String purpose, String choice) {
            this(purpose, choice, false);
        }
    }

    /** A capture. Build with {@link #builder}. Leave {@code idempotencyKey} null to have one generated. */
    public record CaptureRequest(String principal, Boolean childOrWard, Actor actor, String recordedBy, String channel,
            String method, NoticeRef notice, List<Choice> choices, Map<String, Object> custom, String idempotencyKey) {

        public static Builder builder(String principal, Actor actor, String channel, String method) {
            return new Builder(principal, actor, channel, method);
        }

        Map<String, Object> toMap() {
            Map<String, Object> m = new LinkedHashMap<>();
            m.put("principal", principal);
            if (childOrWard != null) {
                m.put("child_or_ward", childOrWard);
            }
            m.put("actor", actor.toMap());
            if (recordedBy != null) {
                m.put("recorded_by", Map.of("subject", recordedBy));
            }
            m.put("channel", channel);
            m.put("method", method);
            if (notice != null) {
                m.put("notice", notice.toMap());
            }
            List<Object> cs = new ArrayList<>();
            for (Choice c : choices) {
                Map<String, Object> cm = new LinkedHashMap<>();
                cm.put("purpose", c.purpose());
                cm.put("choice", c.choice());
                if (c.preselected()) {
                    cm.put("preselected", true);
                }
                cs.add(cm);
            }
            m.put("choices", cs);
            if (custom != null && !custom.isEmpty()) {
                m.put("custom", custom);
            }
            return m;
        }

        public static final class Builder {
            private final String principal;
            private final Actor actor;
            private final String channel;
            private final String method;
            private Boolean childOrWard;
            private String recordedBy;
            private NoticeRef notice;
            private final List<Choice> choices = new ArrayList<>();
            private Map<String, Object> custom;
            private String idempotencyKey;

            private Builder(String principal, Actor actor, String channel, String method) {
                this.principal = principal;
                this.actor = actor;
                this.channel = channel;
                this.method = method;
            }

            public Builder childOrWard(boolean v) {
                this.childOrWard = v;
                return this;
            }

            public Builder recordedBy(String subject) {
                this.recordedBy = subject;
                return this;
            }

            public Builder notice(NoticeRef n) {
                this.notice = n;
                return this;
            }

            public Builder choice(String purpose, String choice) {
                choices.add(new Choice(purpose, choice));
                return this;
            }

            public Builder choice(Choice c) {
                choices.add(c);
                return this;
            }

            public Builder custom(Map<String, Object> c) {
                this.custom = c;
                return this;
            }

            public Builder idempotencyKey(String k) {
                this.idempotencyKey = k;
                return this;
            }

            public CaptureRequest build() {
                return new CaptureRequest(principal, childOrWard, actor, recordedBy, channel, method, notice,
                        List.copyOf(choices), custom, idempotencyKey);
            }
        }
    }

    /** A stored event. */
    public record Event(String id, String type, OffsetDateTime at, String principal, long n, String prev,
            String system, String purpose, String choice, String channel, Map<String, Object> raw) {
        static Event of(Map<String, Object> m) {
            return new Event(str(m, "id"), str(m, "type"), time(m, "at"), str(m, "principal"), (Long) m.get("n"),
                    str(m, "prev"), str(m, "system"), str(m, "purpose"), str(m, "choice"), str(m, "channel"), m);
        }

        static List<Event> list(Object o) {
            return objs(o).stream().map(Event::of).toList();
        }
    }

    /** The state of one purpose in an artefact. */
    public record ArtefactPurpose(String label, String state, boolean valid, String basis, String reason,
            OffsetDateTime until, String legalBasis, Map<String, Object> raw) {
        static ArtefactPurpose of(Map<String, Object> m) {
            return new ArtefactPurpose(str(m, "label"), str(m, "state"), bool(m, "valid"), str(m, "basis"),
                    str(m, "reason"), time(m, "until"), str(m, "legal_basis"), m);
        }
    }

    /** The signed current state of one principal. */
    public record Artefact(String principal, boolean childOrWard, OffsetDateTime asOf, long chainN, String chainHead,
            int configVersion, Map<String, ArtefactPurpose> purposes, String signature, Map<String, Object> raw) {
        static Artefact of(Map<String, Object> m) {
            Map<String, ArtefactPurpose> ps = new LinkedHashMap<>();
            obj(m.get("purposes")).forEach((k, v) -> ps.put(k, ArtefactPurpose.of(obj(v))));
            Map<String, Object> chain = obj(m.get("chain"));
            return new Artefact(str(m, "principal"), bool(m, "child_or_ward"), time(m, "as_of"), (Long) chain.get("n"),
                    str(chain, "head"), ((Long) m.get("config_version")).intValue(), ps, str(m, "signature"), m);
        }
    }

    /** Response to a capture. */
    public record CaptureResult(List<Event> events, Artefact artefact) {
        static CaptureResult of(Map<String, Object> m) {
            return new CaptureResult(Event.list(m.get("events")), Artefact.of(obj(m.get("artefact"))));
        }
    }

    /** One check answer. {@code reason} is set when invalid; {@code basis} and {@code until} when valid. */
    public record CheckResult(String principal, String purpose, boolean valid, String basis, OffsetDateTime until, String reason) {
        static CheckResult of(Map<String, Object> m) {
            return new CheckResult(str(m, "principal"), str(m, "purpose"), bool(m, "valid"), str(m, "basis"),
                    time(m, "until"), str(m, "reason"));
        }
    }

    /** Response to noticeSent. */
    public record NoticeSentResult(Event event, List<String> cleared) {
        @SuppressWarnings("unchecked")
        static NoticeSentResult of(Map<String, Object> m) {
            return new NoticeSentResult(Event.of(obj(m.get("event"))), (List<String>) m.get("cleared"));
        }
    }

    /** A rendered notice: the text as published and the hash a capture must submit. */
    public record Notice(String id, int version, String language, String hash, String text, boolean current, Map<String, Object> raw) {
        static Notice of(Map<String, Object> m) {
            return new Notice(str(m, "id"), ((Long) m.get("version")).intValue(), str(m, "language"), str(m, "hash"),
                    str(m, "text"), bool(m, "current"), m);
        }
    }

    /** One feed item. {@code ackRequired} is true for stop events the caller must acknowledge. */
    public record FeedEntry(long seq, boolean ackRequired, Event event) {
        static FeedEntry of(Map<String, Object> m) {
            return new FeedEntry((Long) m.get("seq"), bool(m, "ack_required"), Event.of(obj(m.get("event"))));
        }
    }

    /** One feed read. {@code nextCursor} is never null; store it for the next read. */
    public record FeedPage(List<FeedEntry> items, long nextCursor, long head) {
        static FeedPage of(Map<String, Object> m) {
            return new FeedPage(objs(m.get("items")).stream().map(FeedEntry::of).toList(), (Long) m.get("next_cursor"), (Long) m.get("head"));
        }
    }

    /** Response to ack. {@code rejected} lists ids that were not pending for this system. */
    public record AckResult(int acknowledged, List<String> rejected) {
        @SuppressWarnings("unchecked")
        static AckResult of(Map<String, Object> m) {
            return new AckResult(((Long) m.get("acknowledged")).intValue(), (List<String>) m.get("rejected"));
        }
    }
}
