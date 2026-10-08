package com.lattiq.consent;

import com.lattiq.consent.Models.Actor;
import com.lattiq.consent.Models.CaptureRequest;
import com.lattiq.consent.Models.CheckResult;
import com.lattiq.consent.Models.FeedEntry;
import com.lattiq.consent.Models.Event;
import com.sun.net.httpserver.HttpServer;
import java.io.IOException;
import java.net.InetSocketAddress;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.nio.file.Path;
import java.time.Duration;
import java.util.ArrayList;
import java.util.List;
import java.util.Map;
import java.util.concurrent.CopyOnWriteArrayList;
import java.util.concurrent.atomic.AtomicInteger;
import java.util.function.BiFunction;

/** Dependency-free tests. Run with test.sh; exits non-zero on any failure. */
public final class Tests {
    static final String EVENT = "{\"id\":\"019254f0-1a2b-7c3d-8e4f-0a1b2c3d4e5f\",\"type\":\"withdrawn\",\"at\":\"2026-10-08T10:15:00+05:30\",\"principal\":\"CUST-0099120\",\"n\":3,\"prev\":\"sha256:0e1d\",\"config_version\":7,\"system\":\"mobile-app\",\"purpose\":\"loan-offers-sms\",\"purpose_version\":3,\"choice\":\"decline\",\"channel\":\"app\",\"method\":\"screen\",\"actor\":{\"type\":\"principal\"}}";
    static final String ARTEFACT = "{\"schema\":\"consent-artefact/1\",\"fiduciary\":{\"id\":\"acme-lending\",\"name\":\"Acme\"},\"principal\":\"CUST-0042871\",\"child_or_ward\":false,\"as_of\":\"2026-10-08T10:15:00+05:30\",\"chain\":{\"n\":4,\"head\":\"sha256:3d1e\"},\"config_version\":7,\"purposes\":{\"loan-offers-sms\":{\"label\":\"SMS\",\"state\":\"active\",\"valid\":true,\"basis\":\"consent\",\"until\":\"2027-09-01T09:00:00+05:30\",\"legal_basis\":\"consent\"}},\"signature\":\"h..s\"}";

    static int failures;
    static final Path TESTDATA = Path.of("../testdata");

    record Req(String method, String path, String query, Map<String, List<String>> headers, String body) {}

    static final List<Req> seen = new CopyOnWriteArrayList<>();

    static void check(boolean ok, String what) {
        if (!ok) {
            failures++;
            System.err.println("FAIL: " + what);
        }
    }

    static HttpServer server(BiFunction<Req, Integer, String[]> handler) throws IOException {
        HttpServer s = HttpServer.create(new InetSocketAddress("127.0.0.1", 0), 0);
        AtomicInteger calls = new AtomicInteger();
        s.createContext("/", ex -> {
            String body = new String(ex.getRequestBody().readAllBytes(), StandardCharsets.UTF_8);
            Req r = new Req(ex.getRequestMethod(), ex.getRequestURI().getRawPath(), ex.getRequestURI().getRawQuery(), ex.getRequestHeaders(), body);
            seen.add(r);
            String[] resp = handler.apply(r, calls.getAndIncrement());
            byte[] out = resp[1].getBytes(StandardCharsets.UTF_8);
            ex.getResponseHeaders().add("Content-Type", Integer.parseInt(resp[0]) >= 400 ? "application/problem+json" : "application/json");
            if (resp.length > 2) {
                ex.getResponseHeaders().add("Retry-After", resp[2]);
            }
            ex.sendResponseHeaders(Integer.parseInt(resp[0]), out.length);
            ex.getResponseBody().write(out);
            ex.close();
        });
        s.start();
        return s;
    }

    static Client client(HttpServer s) {
        return Client.builder("http://127.0.0.1:" + s.getAddress().getPort(), "ck_x_y").userAgent("test").build();
    }

    static void testCapture() throws Exception {
        seen.clear();
        HttpServer s = server((r, n) -> new String[] {"201", "{\"events\":[" + EVENT + "],\"artefact\":" + ARTEFACT + "}"});
        try {
            var req = CaptureRequest.builder("CUST-0099120", Actor.principal(), "app", "screen").choice("loan-offers-sms", "decline").build();
            var res = client(s).capture(req);
            Req r = seen.get(0);
            check(r.path().equals("/v1/captures") && r.method().equals("POST"), "capture path");
            check(!r.headers().get("Idempotency-key").get(0).isEmpty(), "generated idempotency key");
            check(r.headers().get("Authorization").get(0).equals("Bearer ck_x_y"), "bearer");
            check(r.headers().get("User-agent").get(0).startsWith("lattiq-consent-java/") && r.headers().get("User-agent").get(0).endsWith(" test"), "user agent");
            check(Json.parseObject(r.body()).get("choices") instanceof List<?> l && l.size() == 1, "body choices");
            check(res.events().get(0).n() == 3 && res.artefact().chainN() == 4 && res.artefact().purposes().get("loan-offers-sms").valid(), "decoded");
            var keyed = CaptureRequest.builder("p", Actor.principal(), "app", "screen").choice("x", "accept").idempotencyKey("K1").build();
            client(s).capture(keyed);
            check(seen.get(1).headers().get("Idempotency-key").get(0).equals("K1"), "caller idempotency key");
        } finally {
            s.stop(0);
        }
    }

    static void testError() throws Exception {
        HttpServer s = server((r, n) -> n == 0
                ? new String[] {"409", "{\"type\":\"urn:lattiq:consent:problem:capture_refused\",\"title\":\"Capture refused\",\"status\":409,\"errors\":[{\"purpose\":\"p\",\"code\":\"reask_too_soon\"}]}"}
                : new String[] {"502", "bad gateway"});
        try {
            Client c = client(s);
            var req = CaptureRequest.builder("p", Actor.principal(), "app", "screen").choice("x", "accept").build();
            try {
                c.capture(req);
                check(false, "409 did not throw");
            } catch (ConsentException e) {
                check(e.status() == 409 && e.code().equals("capture_refused") && e.errors().get(0).get("code").equals("reask_too_soon"), "problem fields");
            }
            try {
                c.artefact("p");
                check(false, "502 did not throw");
            } catch (ConsentException e) {
                check(e.status() == 502 && e.title().equals("bad gateway") && e.code().isEmpty(), "non-problem body");
            }
        } finally {
            s.stop(0);
        }
    }

    static final String LIMITED = "{\"type\":\"urn:lattiq:consent:problem:rate_limited\",\"title\":\"Rate limited\",\"status\":429}";

    static void testRetryAfter() throws Exception {
        seen.clear();
        List<Long> waits = new ArrayList<>();
        HttpServer s = server((r, n) -> n < 2
                ? new String[] {"429", LIMITED, "7"}
                : new String[] {"200", "{\"results\":[]}"});
        try {
            Client c = Client.builder("http://127.0.0.1:" + s.getAddress().getPort(), "k").sleeper(waits::add).build();
            check(c.check(List.of("A"), List.of("p")).isEmpty(), "429 retried to success");
            check(seen.size() == 3 && waits.equals(List.of(7000L, 7000L)), "waits Retry-After: " + seen.size() + waits);
        } finally {
            s.stop(0);
        }

        seen.clear();
        waits.clear();
        s = server((r, n) -> new String[] {"429", LIMITED, "120"});
        try {
            Client c = Client.builder("http://127.0.0.1:" + s.getAddress().getPort(), "k").sleeper(waits::add).build();
            try {
                c.check(List.of("A"), List.of("p"));
                check(false, "long wait did not throw");
            } catch (ConsentException e) {
                check(e.status() == 429 && e.code().equals("rate_limited") && e.retryAfter().equals(Duration.ofSeconds(120)), "retryAfter set");
            }
            check(seen.size() == 1 && waits.isEmpty(), "a wait over 30s is not taken");
        } finally {
            s.stop(0);
        }

        seen.clear();
        waits.clear();
        s = server((r, n) -> new String[] {n == 0 ? "429" : "503", n == 0 ? LIMITED : "{\"status\":503,\"title\":\"x\"}", "1"});
        try {
            Client c = Client.builder("http://127.0.0.1:" + s.getAddress().getPort(), "k").maxRetries(1).sleeper(waits::add).build();
            try {
                c.check(List.of("A"), List.of("p"));
                check(false, "503 did not throw");
            } catch (ConsentException e) {
                check(e.status() == 503, "503 after one retry");
            }
            check(seen.size() == 2 && waits.equals(List.of(1000L)), "one retry then the 503, which is not retried: " + seen.size());
        } finally {
            s.stop(0);
        }
    }

    static void testCheckAndHistory() throws Exception {
        seen.clear();
        HttpServer s = server((r, n) -> {
            if (r.path().equals("/v1/checks")) {
                return new String[] {"200", "{\"results\":[{\"principal\":\"CUST-0042871\",\"purpose\":\"loan-offers-sms\",\"valid\":true,\"basis\":\"consent\",\"until\":\"2027-09-01T09:00:00+05:30\"},{\"principal\":\"CUST-0099120\",\"purpose\":\"loan-offers-sms\",\"valid\":false,\"reason\":\"withdrawn\"}]}"};
            }
            return r.query() == null
                    ? new String[] {"200", "{\"items\":[" + EVENT + "],\"next_cursor\":\"c2\"}"}
                    : new String[] {"200", "{\"items\":[" + EVENT + "],\"next_cursor\":null}"};
        });
        try {
            Client c = client(s);
            List<CheckResult> rs = c.check(List.of("CUST-0042871", "CUST-0099120"), List.of("loan-offers-sms"));
            check(rs.get(0).valid() && rs.get(0).until() != null && !rs.get(1).valid() && rs.get(1).reason().equals("withdrawn"), "check results");
            int n = 0;
            for (Event e : c.history("a/b")) {
                n++;
            }
            check(n == 2, "history pages");
            check(seen.stream().anyMatch(r -> r.path().equals("/v1/principals/a%2Fb/events") && "cursor=c2".equals(r.query())), "history path and cursor");
        } finally {
            s.stop(0);
        }
    }

    static void testFeed() throws Exception {
        HttpServer s = server((r, n) -> r.query().contains("cursor=0")
                ? new String[] {"200", "{\"items\":[{\"seq\":1,\"ack_required\":false,\"event\":" + EVENT + "}],\"next_cursor\":1,\"head\":3}"}
                : new String[] {"200", "{\"items\":[{\"seq\":3,\"ack_required\":true,\"event\":" + EVENT + "}],\"next_cursor\":3,\"head\":3}"});
        try {
            Client c = client(s);
            check(c.readFeed(0, 1).nextCursor() == 1, "readFeed page");
            Client.Feed feed = c.feed(0, 1);
            List<Long> seqs = new ArrayList<>();
            for (FeedEntry e : feed) {
                seqs.add(e.seq());
            }
            check(seqs.equals(List.of(1L, 3L)) && feed.cursor() == 3, "feed entries and cursor: " + seqs + feed.cursor());
        } finally {
            s.stop(0);
        }
    }

    static void testFollow() throws Exception {
        seen.clear();
        HttpServer s = server((r, n) -> {
            if (r.path().equals("/v1/feed/acks")) {
                return new String[] {"200", "{\"acknowledged\":1,\"rejected\":[]}"};
            }
            return r.query().contains("cursor=0")
                    ? new String[] {"200", "{\"items\":[{\"seq\":90412,\"ack_required\":true,\"event\":" + EVENT + "},{\"seq\":90413,\"ack_required\":false,\"event\":" + EVENT + "}],\"next_cursor\":90413,\"head\":90413}"}
                    : new String[] {"200", "{\"items\":[],\"next_cursor\":90413,\"head\":90413}"};
        });
        try {
            List<Long> handled = new ArrayList<>();
            List<Long> saved = new ArrayList<>();
            try {
                client(s).follow(0, e -> handled.add(e.seq()), Client.FollowOptions.defaults()
                        .withPollInterval(Duration.ofMillis(5))
                        .withCursorSaved(c -> {
                            saved.add(c);
                            if (saved.size() == 2) {
                                throw new IllegalStateException("stop");
                            }
                        }));
            } catch (IllegalStateException e) {
                check(e.getMessage().equals("stop"), "follow stop");
            }
            long acks = seen.stream().filter(r -> r.path().equals("/v1/feed/acks")).count();
            check(handled.equals(List.of(90412L, 90413L)) && acks == 1 && saved.get(0) == 90413L, "follow handled/acked/saved: " + handled + acks + saved);
            check(seen.stream().filter(r -> r.path().equals("/v1/feed/acks")).allMatch(r -> r.body().contains("019254f0-1a2b-7c3d-8e4f-0a1b2c3d4e5f") && !r.body().contains("90413")), "ack body");

            seen.clear();
            try {
                client(s).follow(0, e -> {
                    throw new Exception("boom");
                }, Client.FollowOptions.defaults());
                check(false, "handler failure swallowed");
            } catch (Exception e) {
                check(e.getMessage().equals("boom"), "handler failure rethrown");
            }
            check(seen.stream().noneMatch(r -> r.path().equals("/v1/feed/acks")), "failed entry not acked");
        } finally {
            s.stop(0);
        }
    }

    static void testNoticeAndEvidence() throws Exception {
        seen.clear();
        HttpServer s = server((r, n) -> r.path().startsWith("/v1/notices/")
                ? new String[] {"200", "{\"id\":\"onboarding\",\"version\":5,\"language\":\"hi\",\"hash\":\"sha256:9f\",\"text\":\"t\\n\",\"current\":true}"}
                : new String[] {"200", "{\"a\": 1}"});
        try {
            Client c = client(s);
            var n = c.notice("onboarding", "hi");
            check(n.version() == 5 && n.current() && "lang=hi".equals(seen.get(0).query()), "notice");
            check(c.evidence("CUST-1", true).equals("{\"a\": 1}") && "checks=true".equals(seen.get(1).query()), "evidence bytes");
        } finally {
            s.stop(0);
        }
    }

    static void testVerify() throws Exception {
        if (!Files.exists(TESTDATA.resolve("evidence.json"))) {
            check(false, "fixture ../testdata/evidence.json missing");
            return;
        }
        String doc = Files.readString(TESTDATA.resolve("evidence.json"));
        String jwks = Files.readString(TESTDATA.resolve("jwks.json"));
        var r = Verifier.verify(doc, jwks);
        check(r.ok(), "fixture verifies: " + r.failures());

        check(r.checks().equals(List.of("signature", "event_hashes", "chain_links", "chain_head", "artefact_signature", "notice_hashes")),
                "checks listed in order: " + r.checks());
        int head = doc.indexOf("\"head\": \"sha256:") + "\"head\": \"sha256:".length();
        String[][] mutations = {
            {"\"channel\": \"app\"", "\"channel\": \"apq\""},
            {"CUST-0042871", "CUST-0042872"},
            {doc.substring(head, head + 1), doc.charAt(head) == '0' ? "1" : "0"},
            {"2026-10-08T10:03:00+05:30", "2026-10-08T10:03:01+05:30"},
        };
        for (String[] m : mutations) {
            String mutated = doc.replaceFirst(java.util.regex.Pattern.quote(m[0]), m[1]);
            check(!mutated.equals(doc), "mutation applies: " + m[0]);
            check(rejects(mutated, jwks), "mutation rejected: " + m[0]);
        }
        int sig = doc.lastIndexOf("\"signature\"") + 15;
        for (int off = sig; off < sig + 25; off++) {
            char[] cs = doc.toCharArray();
            cs[off] = cs[off] == 'A' ? 'B' : 'A';
            check(rejects(new String(cs), jwks), "signature flip at " + off);
        }
        String notice = doc.replaceFirst("# How Acme Lending", "# How Acme Lendinq");
        check(!notice.equals(doc) && failsCheck(notice, jwks, "notice_hashes"), "altered notice text fails notice_hashes");
        String artefact = doc.replace("\"config_version\": 1,", "\"config_version\": 2,");
        check(!artefact.equals(doc) && failsCheck(artefact, jwks, "artefact_signature"), "altered artefact fails artefact_signature");
        String retired = jwks.replace("\"created_at\": \"2026-10-08T03:30:00Z\"", "\"created_at\": \"2026-10-08T03:30:00Z\", \"retired_at\": \"2026-10-08T04:00:00Z\"");
        check(!retired.equals(jwks) && !Verifier.verify(doc, retired).ok(), "retired key rejects later document");
        String late = jwks.replace("2026-10-08T03:30:00Z", "2026-10-08T04:34:00Z");
        check(!Verifier.verify(doc, late).ok(), "key created after document rejects it");
    }

    static boolean failsCheck(String doc, String jwks, String check) {
        return Verifier.verify(doc, jwks).failures().stream().anyMatch(f -> f.check().equals(check));
    }

    static boolean rejects(String doc, String jwks) {
        try {
            return !Verifier.verify(doc, jwks).ok();
        } catch (IllegalArgumentException e) {
            return true;
        }
    }

    static void testJcs() {
        Object v = Json.parse("{\"b\": [1, true, null, \"\\u00e9\\n\"], \"a\": {\"z\": -3, \"\\ud83d\\ude00\": 0}, \"\\ue000\": \"x\"}");
        String want = "{\"a\":{\"z\":-3,\"\uD83D\uDE00\":0},\"b\":[1,true,null,\"\u00e9\\n\"],\"\uE000\":\"x\"}";
        check(Jcs.canonicalize(v).equals(want), "jcs ordering and escapes: " + Jcs.canonicalize(v));
        for (String bad : new String[] {"{\"a\":1.5}", "{\"a\":1e3}", "{\"a\":9007199254740992}", "{\"a\":1,\"a\":2}"}) {
            try {
                Jcs.canonicalize(Json.parse(bad));
                check(false, "accepted " + bad);
            } catch (IllegalArgumentException expected) {
                // rejected
            }
        }
    }

    public static void main(String[] args) throws Exception {
        testJcs();
        testCapture();
        testError();
        testRetryAfter();
        testCheckAndHistory();
        testFeed();
        testFollow();
        testNoticeAndEvidence();
        testVerify();
        System.out.println(failures == 0 ? "ok: all tests passed" : "FAILED: " + failures);
        System.exit(failures == 0 ? 0 : 1);
    }
}
