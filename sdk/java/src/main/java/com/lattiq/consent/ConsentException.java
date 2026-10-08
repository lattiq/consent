package com.lattiq.consent;

import java.time.Duration;
import java.util.List;
import java.util.Map;

/**
 * A non-2xx response. Carries the RFC 9457 problem fields; {@link #errors()} holds the
 * per-item findings of a 409 capture_refused or a 422.
 */
public final class ConsentException extends RuntimeException {
    private static final long serialVersionUID = 1L;
    private static final String PREFIX = "urn:lattiq:consent:problem:";

    private final int status;
    private final String type;
    private final String title;
    private final String detail;
    private final String instance;
    private final transient List<Map<String, Object>> errors;
    private final Duration retryAfter;

    ConsentException(int status, String type, String title, String detail, String instance, List<Map<String, Object>> errors,
            Duration retryAfter) {
        super("consent: " + status + " " + title + (detail == null ? "" : ": " + detail));
        this.status = status;
        this.type = type;
        this.title = title;
        this.detail = detail;
        this.instance = instance;
        this.errors = errors;
        this.retryAfter = retryAfter;
    }

    public int status() {
        return status;
    }

    public String type() {
        return type;
    }

    public String title() {
        return title;
    }

    public String detail() {
        return detail;
    }

    public String instance() {
        return instance;
    }

    public List<Map<String, Object>> errors() {
        return errors;
    }

    /** The wait the server asked for in {@code Retry-After}, as on a 429 {@code rate_limited}; null if it sent none. */
    public Duration retryAfter() {
        return retryAfter;
    }

    /** The problem slug, for example {@code capture_refused}; empty when the type is not ours. */
    public String code() {
        return type != null && type.startsWith(PREFIX) ? type.substring(PREFIX.length()) : "";
    }

    @SuppressWarnings("unchecked")
    static ConsentException from(int status, String body, String retryAfterHeader) {
        Duration retryAfter = parseRetryAfter(retryAfterHeader);
        try {
            Map<String, Object> p = Json.parseObject(body);
            if (p.get("status") instanceof Long st) {
                List<Map<String, Object>> errs = p.get("errors") instanceof List<?> l ? (List<Map<String, Object>>) l : List.of();
                return new ConsentException(st.intValue(), (String) p.get("type"), (String) p.get("title"),
                        (String) p.get("detail"), (String) p.get("instance"), errs, retryAfter);
            }
        } catch (RuntimeException e) {
            // not a problem document; fall through
        }
        String t = body.strip();
        return new ConsentException(status, null, t.length() > 200 ? t.substring(0, 200) : t, null, null, List.of(), retryAfter);
    }

    /** Whole seconds, the only form the server sends; null when absent or unreadable. */
    private static Duration parseRetryAfter(String h) {
        try {
            long n = h == null ? -1 : Long.parseLong(h.strip());
            return n < 0 ? null : Duration.ofSeconds(n);
        } catch (NumberFormatException e) {
            return null;
        }
    }
}
