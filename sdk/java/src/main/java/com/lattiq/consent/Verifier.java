package com.lattiq.consent;

import java.nio.charset.StandardCharsets;
import java.security.GeneralSecurityException;
import java.security.KeyFactory;
import java.security.PublicKey;
import java.security.Signature;
import java.security.spec.X509EncodedKeySpec;
import java.time.OffsetDateTime;
import java.util.ArrayList;
import java.util.Base64;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;
import java.util.Objects;

/**
 * Offline verification of an evidence export (design section 11): the six checks listed in
 * {@link #CHECKS}, in that order. Notice hashes are sha256 over the UTF-8 text as given.
 * Deriving the artefact from the events is server-side: {@code consent evidence verify} or
 * {@code POST /v1/evidence/verify}.
 */
public final class Verifier {
    private static final Base64.Decoder B64URL = Base64.getUrlDecoder();
    private static final byte[] ED25519_X509_PREFIX = {0x30, 0x2a, 0x30, 0x05, 0x06, 0x03, 0x2b, 0x65, 0x70, 0x03, 0x21, 0x00};

    /** The checks a report lists, in the order they run. */
    public static final List<String> CHECKS =
            List.of("signature", "event_hashes", "chain_links", "chain_head", "artefact_signature", "notice_hashes");

    private Verifier() {}

    /** One failed step. {@code check} is one of {@link #CHECKS}. */
    public record Failure(String check, String message, String eventId) {}

    /** The result. {@code ok} is true when there are no failures; {@code checks} is {@link #CHECKS}. */
    public record Report(boolean ok, List<String> checks, List<Failure> failures) {}

    /**
     * Verifies {@code document} against {@code jwks} (the body of GET /v1/jwks). Throws
     * {@link IllegalArgumentException} when either input is not readable JSON of the expected shape;
     * a document that fails a check yields a report with {@code ok} false.
     */
    @SuppressWarnings("unchecked")
    public static Report verify(String document, String jwks) {
        List<Failure> fails = new ArrayList<>();
        Map<String, Object> doc = Json.parseObject(document);
        List<Map<String, Object>> keys = (List<Map<String, Object>>) Json.parseObject(jwks).get("keys");
        try {
            return check(doc, keys, fails);
        } catch (ClassCastException | NullPointerException | java.time.format.DateTimeParseException e) {
            throw new IllegalArgumentException("evidence document has an unexpected shape: " + e.getMessage(), e);
        }
    }

    @SuppressWarnings("unchecked")
    private static Report check(Map<String, Object> doc, List<Map<String, Object>> keys, List<Failure> fails) {
        if (!"consent-evidence/1".equals(doc.get("schema"))) {
            fails.add(new Failure("signature", "schema is not consent-evidence/1", null));
        }
        signature("signature", doc, OffsetDateTime.parse((String) doc.get("exported_at")), keys, fails);

        List<Map<String, Object>> events = (List<Map<String, Object>>) doc.get("events");
        String principal = (String) doc.get("principal");
        String[] hashes = new String[events.size()];
        for (int i = 0; i < events.size(); i++) {
            Map<String, Object> ev = events.get(i);
            String id = (String) ev.get("id");
            if (!Objects.equals(ev.get("n"), (long) (i + 1))) {
                fails.add(new Failure("event_hashes", "event at position " + (i + 1) + " carries n = " + ev.get("n"), id));
            }
            if (!Objects.equals(ev.get("principal"), principal)) {
                fails.add(new Failure("event_hashes", "event belongs to principal " + ev.get("principal"), id));
            }
            try {
                hashes[i] = Jcs.sha256(Jcs.canonicalize(ev));
            } catch (IllegalArgumentException e) {
                fails.add(new Failure("event_hashes", e.getMessage(), id));
            }
        }
        for (int i = 0; i < events.size(); i++) {
            Object prev = events.get(i).get("prev");
            String id = (String) events.get(i).get("id");
            if (i == 0 && prev != null) {
                fails.add(new Failure("chain_links", "first event carries prev", id));
            } else if (i > 0 && !Objects.equals(prev, hashes[i - 1])) {
                fails.add(new Failure("chain_links", "prev does not match the hash of event " + i, id));
            }
        }
        Map<String, Object> chain = (Map<String, Object>) doc.get("chain");
        if (!Objects.equals(chain.get("n"), (long) events.size())) {
            fails.add(new Failure("chain_head", "chain.n is " + chain.get("n") + " but the document holds " + events.size() + " events", null));
        }
        Object head = chain.get("head");
        if (events.isEmpty() ? head != null : !Objects.equals(head, hashes[hashes.length - 1])) {
            fails.add(new Failure("chain_head", "head does not match the hash of the last event", null));
        }

        Map<String, Object> art = (Map<String, Object>) doc.get("artefact");
        signature("artefact_signature", art, OffsetDateTime.parse((String) art.get("as_of")), keys, fails);
        if (!Objects.equals(art.get("chain"), chain)) {
            fails.add(new Failure("chain_head", "artefact chain differs from the document chain", null));
        }
        noticeHashes(doc, events, fails);
        return new Report(fails.isEmpty(), CHECKS, fails);
    }

    /** Every notice text hashes to its claim, and every event's notice is among them. */
    @SuppressWarnings("unchecked")
    private static void noticeHashes(Map<String, Object> doc, List<Map<String, Object>> events, List<Failure> fails) {
        List<Map<String, Object>> notices = (List<Map<String, Object>>) doc.get("notices");
        for (Map<String, Object> n : notices) {
            if (!Objects.equals(Jcs.sha256((String) n.get("text")), n.get("hash"))) {
                fails.add(new Failure("notice_hashes", "notice " + n.get("id") + " version " + n.get("version")
                        + " (" + n.get("language") + ") does not hash to " + n.get("hash"), null));
            }
        }
        for (Map<String, Object> ev : events) {
            Map<String, Object> ref = (Map<String, Object>) ev.get("notice");
            if (ref == null) {
                continue;
            }
            boolean found = notices.stream().anyMatch(n -> Objects.equals(n.get("id"), ref.get("id"))
                    && Objects.equals(n.get("version"), ref.get("version"))
                    && Objects.equals(n.get("language"), ref.get("language"))
                    && Objects.equals(n.get("hash"), ref.get("hash"))
                    && (ref.get("privacy_policy_hash") == null
                            || Objects.equals(n.get("privacy_policy_hash"), ref.get("privacy_policy_hash"))));
            if (!found) {
                fails.add(new Failure("notice_hashes", "event references notice " + ref.get("id") + " version "
                        + ref.get("version") + " (" + ref.get("language") + ") " + ref.get("hash")
                        + ", which the document does not carry", (String) ev.get("id")));
            }
        }
    }

    /** Verifies the detached JWS over the canonical form of {@code object} without its signature. */
    private static void signature(String check, Map<String, Object> object, OffsetDateTime at,
            List<Map<String, Object>> keys, List<Failure> fails) {
        try {
            Map<String, Object> unsigned = new LinkedHashMap<>(object);
            Object jws = unsigned.remove("signature");
            byte[] payload = Jcs.canonicalize(unsigned).getBytes(StandardCharsets.UTF_8);
            verifyJws(keys, jws instanceof String s ? s : "", payload, at);
        } catch (IllegalArgumentException | GeneralSecurityException e) {
            fails.add(new Failure(check, e.getMessage(), null));
        }
    }

    @SuppressWarnings("unchecked")
    private static void verifyJws(List<Map<String, Object>> keys, String jws, byte[] payload, OffsetDateTime at)
            throws GeneralSecurityException {
        String[] parts = jws.split("\\.", -1);
        if (parts.length != 3 || !parts[1].isEmpty()) {
            throw new IllegalArgumentException("not a detached compact JWS");
        }
        Map<String, Object> hdr = Json.parseObject(new String(B64URL.decode(parts[0]), StandardCharsets.UTF_8));
        if (!"EdDSA".equals(hdr.get("alg"))) {
            throw new IllegalArgumentException("alg " + hdr.get("alg") + ", want EdDSA");
        }
        if (!Boolean.FALSE.equals(hdr.get("b64"))) {
            throw new IllegalArgumentException("b64 must be false");
        }
        if (!List.of("b64").equals(hdr.get("crit"))) {
            throw new IllegalArgumentException("crit must be [\"b64\"]");
        }
        Map<String, Object> key = keys.stream().filter(k -> Objects.equals(k.get("kid"), hdr.get("kid"))).findFirst()
                .orElseThrow(() -> new IllegalArgumentException("unknown kid " + hdr.get("kid")));
        OffsetDateTime created = OffsetDateTime.parse((String) key.get("created_at"));
        OffsetDateTime retired = key.get("retired_at") == null ? null : OffsetDateTime.parse((String) key.get("retired_at"));
        if (at.isBefore(created) || (retired != null && !at.isBefore(retired))) {
            throw new IllegalArgumentException("key " + key.get("kid") + " not valid at " + at);
        }
        byte[] x = B64URL.decode((String) key.get("x"));
        if (!"OKP".equals(key.get("kty")) || !"Ed25519".equals(key.get("crv")) || x.length != 32) {
            throw new IllegalArgumentException("key " + key.get("kid") + " is not an Ed25519 public key");
        }
        byte[] spki = new byte[ED25519_X509_PREFIX.length + 32];
        System.arraycopy(ED25519_X509_PREFIX, 0, spki, 0, ED25519_X509_PREFIX.length);
        System.arraycopy(x, 0, spki, ED25519_X509_PREFIX.length, 32);
        PublicKey pub = KeyFactory.getInstance("Ed25519").generatePublic(new X509EncodedKeySpec(spki));
        Signature sig = Signature.getInstance("Ed25519");
        sig.initVerify(pub);
        sig.update((parts[0] + ".").getBytes(StandardCharsets.US_ASCII));
        sig.update(payload);
        if (!sig.verify(B64URL.decode(parts[2]))) {
            throw new IllegalArgumentException("signature does not verify under key " + key.get("kid"));
        }
    }
}
