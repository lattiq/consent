package com.lattiq.consent;

import com.lattiq.consent.Models.AckResult;
import com.lattiq.consent.Models.Actor;
import com.lattiq.consent.Models.Artefact;
import com.lattiq.consent.Models.CaptureRequest;
import com.lattiq.consent.Models.CaptureResult;
import com.lattiq.consent.Models.CheckResult;
import com.lattiq.consent.Models.Event;
import com.lattiq.consent.Models.FeedEntry;
import com.lattiq.consent.Models.FeedPage;
import com.lattiq.consent.Models.Notice;
import com.lattiq.consent.Models.NoticeRef;
import com.lattiq.consent.Models.NoticeSentResult;
import java.io.IOException;
import java.io.UncheckedIOException;
import java.net.URI;
import java.net.URLEncoder;
import java.net.http.HttpClient;
import java.net.http.HttpRequest;
import java.net.http.HttpResponse;
import java.nio.charset.StandardCharsets;
import java.time.Duration;
import java.util.ArrayList;
import java.util.Iterator;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;
import java.util.NoSuchElementException;
import java.util.UUID;
import java.util.function.LongConsumer;

/** Client for one Consent Lifecycle Manager server. Safe for concurrent use. */
public final class Client {
    public static final String VERSION = "1.0.0";

    private final String base;
    private final String token;
    private final String userAgent;
    private final Duration timeout;
    private final HttpClient http;
    private final int maxRetries;
    private final LongConsumer sleeper;

    /** The longest {@code Retry-After} the client sleeps through. */
    private static final Duration MAX_RETRY_WAIT = Duration.ofSeconds(30);

    private Client(Builder b) {
        this.base = b.baseUrl.replaceAll("/+$", "") + "/v1";
        this.token = b.token;
        this.userAgent = "lattiq-consent-java/" + VERSION + (b.userAgent == null ? "" : " " + b.userAgent);
        this.timeout = b.timeout;
        this.http = b.http != null ? b.http : HttpClient.newBuilder().connectTimeout(b.timeout).build();
        this.maxRetries = b.maxRetries;
        this.sleeper = b.sleeper;
    }

    /**
     * Starts a client for the server at {@code baseUrl}. The token is a system API key
     * {@code ck_<id>_<secret>} or an OIDC bearer token. The /v1 prefix is added by the client.
     */
    public static Builder builder(String baseUrl, String token) {
        return new Builder(baseUrl, token);
    }

    public static final class Builder {
        private final String baseUrl;
        private final String token;
        private Duration timeout = Duration.ofSeconds(10);
        private String userAgent;
        private HttpClient http;
        private int maxRetries = 2;
        private LongConsumer sleeper = Client::sleep;

        private Builder(String baseUrl, String token) {
            this.baseUrl = baseUrl;
            this.token = token;
        }

        /** Per-request timeout. Default 10 seconds. */
        public Builder timeout(Duration d) {
            this.timeout = d;
            return this;
        }

        /** Appends a product token to the User-Agent. */
        public Builder userAgent(String ua) {
            this.userAgent = ua;
            return this;
        }

        /** Uses your own HttpClient, for proxies or TLS settings. */
        public Builder httpClient(HttpClient c) {
            this.http = c;
            return this;
        }

        /**
         * How many times a request answered 429 is sent again after the server's {@code Retry-After}
         * wait. Default 2; 0 turns retrying off. A 429 is refused before the server does any work, so a
         * retry is always safe. A wait over 30 seconds is not taken: the exception is thrown with
         * {@link ConsentException#retryAfter()} set.
         */
        public Builder maxRetries(int n) {
            this.maxRetries = Math.max(n, 0);
            return this;
        }

        /** Replaces the retry wait, for tests. */
        Builder sleeper(LongConsumer millis) {
            this.sleeper = millis;
            return this;
        }

        public Client build() {
            return new Client(this);
        }
    }

    private static String newIdempotencyKey() {
        return UUID.randomUUID().toString();
    }

    private static void sleep(long millis) {
        try {
            Thread.sleep(millis);
        } catch (InterruptedException e) {
            Thread.currentThread().interrupt();
            throw new IllegalStateException("interrupted", e);
        }
    }

    /** Sends the request and, on 429, waits {@code Retry-After} and sends it again, up to maxRetries times. */
    private String send(String method, String path, Map<String, String> query, String idemKey, Object body) {
        for (int tries = 0;; tries++) {
            try {
                return sendOnce(method, path, query, idemKey, body);
            } catch (ConsentException e) {
                Duration wait = e.retryAfter() == null || e.retryAfter().compareTo(Duration.ofSeconds(1)) < 0
                        ? Duration.ofSeconds(1) : e.retryAfter();
                if (e.status() != 429 || tries >= maxRetries || wait.compareTo(MAX_RETRY_WAIT) > 0) {
                    throw e;
                }
                sleeper.accept(wait.toMillis());
            }
        }
    }

    private String sendOnce(String method, String path, Map<String, String> query, String idemKey, Object body) {
        StringBuilder url = new StringBuilder(base).append(path);
        if (query != null && !query.isEmpty()) {
            char sep = '?';
            for (Map.Entry<String, String> e : query.entrySet()) {
                url.append(sep).append(enc(e.getKey())).append('=').append(enc(e.getValue()));
                sep = '&';
            }
        }
        HttpRequest.Builder rb = HttpRequest.newBuilder(URI.create(url.toString()))
                .timeout(timeout)
                .header("Accept", "application/json, application/problem+json")
                .header("User-Agent", userAgent);
        if (token != null && !token.isEmpty()) {
            rb.header("Authorization", "Bearer " + token);
        }
        if (idemKey != null) {
            rb.header("Idempotency-Key", idemKey);
        }
        if (body != null) {
            rb.header("Content-Type", "application/json");
            rb.method(method, HttpRequest.BodyPublishers.ofString(Json.write(body)));
        } else {
            rb.method(method, HttpRequest.BodyPublishers.noBody());
        }
        try {
            HttpResponse<String> r = http.send(rb.build(), HttpResponse.BodyHandlers.ofString(StandardCharsets.UTF_8));
            if (r.statusCode() / 100 != 2) {
                throw ConsentException.from(r.statusCode(), r.body(), r.headers().firstValue("Retry-After").orElse(null));
            }
            return r.body();
        } catch (IOException e) {
            throw new UncheckedIOException(e);
        } catch (InterruptedException e) {
            Thread.currentThread().interrupt();
            throw new IllegalStateException("interrupted", e);
        }
    }

    private Map<String, Object> call(String method, String path, Map<String, String> query, String idemKey, Object body) {
        return Json.parseObject(send(method, path, query, idemKey, body));
    }

    private static String enc(String s) {
        return URLEncoder.encode(s, StandardCharsets.UTF_8).replace("+", "%20");
    }

    private static String principalPath(String p, String suffix) {
        return "/principals/" + enc(p) + suffix;
    }

    private static String orNew(String key) {
        return key == null || key.isEmpty() ? newIdempotencyKey() : key;
    }

    /** Records choices. Without an idempotency key on the request, one is generated. */
    public CaptureResult capture(CaptureRequest req) {
        return CaptureResult.of(call("POST", "/captures", null, orNew(req.idempotencyKey()), req.toMap()));
    }

    /** One result per principal per purpose, in request order. Up to 1000 principals and 50 purposes. */
    @SuppressWarnings("unchecked")
    public List<CheckResult> check(List<String> principals, List<String> purposes) {
        Map<String, Object> body = new LinkedHashMap<>();
        body.put("principals", principals);
        body.put("purposes", purposes);
        Map<String, Object> out = call("POST", "/checks", null, null, body);
        return ((List<Map<String, Object>>) out.get("results")).stream().map(CheckResult::of).toList();
    }

    /** The signed current state of a principal. */
    public Artefact artefact(String principal) {
        return Artefact.of(call("GET", principalPath(principal, ""), null, null, null));
    }

    /** A principal's events in chain order. Pages are fetched lazily as the iterator advances. */
    public Iterable<Event> history(String principal) {
        return () -> new Iterator<>() {
            private Iterator<Event> page = List.<Event>of().iterator();
            private String cursor;
            private boolean more = true;

            @Override
            public boolean hasNext() {
                while (!page.hasNext() && more) {
                    Map<String, String> q = new LinkedHashMap<>();
                    if (cursor != null) {
                        q.put("cursor", cursor);
                    }
                    Map<String, Object> out = call("GET", principalPath(principal, "/events"), q, null, null);
                    page = Event.list(out.get("items")).iterator();
                    cursor = (String) out.get("next_cursor");
                    more = cursor != null && !cursor.isEmpty();
                }
                return page.hasNext();
            }

            @Override
            public Event next() {
                if (!hasNext()) {
                    throw new NoSuchElementException();
                }
                return page.next();
            }
        };
    }

    /** Records that the s.5(2) notice was sent. {@code recordedBy} and {@code idempotencyKey} may be null. */
    public NoticeSentResult noticeSent(String principal, NoticeRef notice, String channel, Actor actor,
            String recordedBy, String idempotencyKey) {
        Map<String, Object> body = new LinkedHashMap<>();
        body.put("notice", notice.toMap());
        body.put("channel", channel);
        body.put("actor", actor.toMap());
        if (recordedBy != null) {
            body.put("recorded_by", Map.of("subject", recordedBy));
        }
        return NoticeSentResult.of(call("POST", principalPath(principal, "/notice-sent"), null, orNew(idempotencyKey), body));
    }

    /** The current version of a notice in a language. */
    public Notice notice(String id, String lang) {
        return notice(id, lang, 0);
    }

    /** A specific notice version; 0 means the current one. */
    public Notice notice(String id, String lang, int version) {
        Map<String, String> q = new LinkedHashMap<>();
        q.put("lang", lang);
        if (version > 0) {
            q.put("version", Integer.toString(version));
        }
        return Notice.of(call("GET", "/notices/" + enc(id), q, null, null));
    }

    /** The evidence export for a principal, as the exact text the server sent. Store it unchanged. */
    public String evidence(String principal, boolean withChecks) {
        return send("GET", principalPath(principal, "/evidence"), withChecks ? Map.of("checks", "true") : null, null, null);
    }

    /** The public signing keys, in the form {@link Verifier#verify} accepts. */
    public String jwks() {
        return send("GET", "/jwks", null, null, null);
    }

    /** Reads one feed page after {@code cursor} (0 starts from the beginning). {@code limit} 0 uses the server default. */
    public FeedPage readFeed(long cursor, int limit) {
        Map<String, String> q = new LinkedHashMap<>();
        q.put("cursor", Long.toString(cursor));
        if (limit > 0) {
            q.put("limit", Integer.toString(limit));
        }
        return FeedPage.of(call("GET", "/feed", q, null, null));
    }

    /** Iterates the feed from {@code cursor} until it reaches the head. {@code limit} 0 uses the server default. */
    public Feed feed(long cursor, int limit) {
        return new Feed(cursor, limit);
    }

    /** The feed from {@code cursor} to the head. Persist {@link #cursor} to resume; it is advanced as entries are read. */
    public final class Feed implements Iterable<FeedEntry> {
        private long cursor;
        private final int limit;

        private Feed(long cursor, int limit) {
            this.cursor = cursor;
            this.limit = limit;
        }

        /** The seq of the last entry read, or the server's next cursor once a page is consumed. */
        public long cursor() {
            return cursor;
        }

        @Override
        public Iterator<FeedEntry> iterator() {
            return new Iterator<>() {
                private Iterator<FeedEntry> page = List.<FeedEntry>of().iterator();
                private FeedPage last;

                @Override
                public boolean hasNext() {
                    while (!page.hasNext()) {
                        if (last != null) {
                            cursor = last.nextCursor();
                            if (cursor >= last.head()) {
                                return false;
                            }
                        }
                        last = readFeed(cursor, limit);
                        page = last.items().iterator();
                    }
                    return true;
                }

                @Override
                public FeedEntry next() {
                    if (!hasNext()) {
                        throw new NoSuchElementException();
                    }
                    FeedEntry e = page.next();
                    cursor = e.seq();
                    return e;
                }
            };
        }
    }

    /** Acknowledges that processing stopped for these event ids. Idempotent. */
    public AckResult ack(List<String> eventIds) {
        return AckResult.of(call("POST", "/feed/acks", null, newIdempotencyKey(), Map.of("events", eventIds)));
    }

    /** Handles one feed entry. Throwing stops {@link #follow}. */
    @FunctionalInterface
    public interface FeedHandler {
        void handle(FeedEntry entry) throws Exception;
    }

    /** Options for {@link #follow}. */
    public record FollowOptions(Duration pollInterval, int limit, LongConsumer cursorSaved) {
        public static FollowOptions defaults() {
            return new FollowOptions(Duration.ofSeconds(2), 0, null);
        }

        /** Called with the new cursor after each page is handled and acknowledged. Store it there. */
        public FollowOptions withCursorSaved(LongConsumer fn) {
            return new FollowOptions(pollInterval, limit, fn);
        }

        public FollowOptions withPollInterval(Duration d) {
            return new FollowOptions(d, limit, cursorSaved);
        }

        public FollowOptions withLimit(int n) {
            return new FollowOptions(pollInterval, n, cursorSaved);
        }
    }

    /**
     * Reads the feed from {@code cursor} until the thread is interrupted or the handler throws,
     * calling {@code handler} once per entry in order. After the handler returns normally for an
     * entry with {@code ackRequired}, its event is acknowledged (one batch per page, and before a
     * handler failure is rethrown). The cursor does not advance past a failed entry. Nothing is
     * stored; use {@link FollowOptions#withCursorSaved}. Interruption ends the loop by throwing
     * {@link InterruptedException}.
     */
    public void follow(long cursor, FeedHandler handler, FollowOptions opts) throws Exception {
        while (true) {
            FeedPage page = readFeed(cursor, opts.limit());
            List<String> acks = new ArrayList<>();
            Exception failure = null;
            for (FeedEntry e : page.items()) {
                try {
                    handler.handle(e);
                } catch (Exception ex) {
                    failure = ex;
                    break;
                }
                if (e.ackRequired()) {
                    acks.add(e.event().id());
                }
            }
            if (!acks.isEmpty()) {
                try {
                    ack(acks);
                } catch (RuntimeException ex) {
                    if (failure == null) {
                        throw ex;
                    }
                }
            }
            if (failure != null) {
                throw failure;
            }
            cursor = page.nextCursor();
            if (opts.cursorSaved() != null) {
                opts.cursorSaved().accept(cursor);
            }
            if (cursor >= page.head()) {
                Thread.sleep(opts.pollInterval().toMillis());
            }
        }
    }
}
