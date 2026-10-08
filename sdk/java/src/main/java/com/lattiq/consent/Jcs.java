package com.lattiq.consent;

import java.security.MessageDigest;
import java.security.NoSuchAlgorithmException;
import java.util.ArrayList;
import java.util.HexFormat;
import java.util.List;
import java.util.Map;

/**
 * RFC 8785 canonical JSON for the value set the server writes: objects, arrays, strings,
 * booleans, null and integers within +-(2^53-1). Anything else is an error.
 */
final class Jcs {
    private static final long MAX_SAFE = (1L << 53) - 1;

    private Jcs() {}

    static String canonicalize(Object v) {
        StringBuilder b = new StringBuilder();
        write(b, v);
        return b.toString();
    }

    static String sha256(String canonical) {
        try {
            byte[] sum = MessageDigest.getInstance("SHA-256").digest(canonical.getBytes(java.nio.charset.StandardCharsets.UTF_8));
            return "sha256:" + HexFormat.of().formatHex(sum);
        } catch (NoSuchAlgorithmException e) {
            throw new IllegalStateException(e);
        }
    }

    private static void write(StringBuilder b, Object v) {
        if (v == null) {
            b.append("null");
        } else if (v instanceof Boolean x) {
            b.append(x);
        } else if (v instanceof Long n) {
            if (n > MAX_SAFE || n < -MAX_SAFE) {
                throw new IllegalArgumentException("integer " + n + " outside the 2^53 safe range");
            }
            b.append(n);
        } else if (v instanceof String s) {
            string(b, s);
        } else if (v instanceof List<?> a) {
            b.append('[');
            for (int i = 0; i < a.size(); i++) {
                if (i > 0) {
                    b.append(',');
                }
                write(b, a.get(i));
            }
            b.append(']');
        } else if (v instanceof Map<?, ?> m) {
            // String.compareTo orders by UTF-16 code units, as RFC 8785 section 3.2.3 requires.
            List<String> keys = new ArrayList<>();
            for (Object k : m.keySet()) {
                keys.add((String) k);
            }
            keys.sort(null);
            b.append('{');
            for (int i = 0; i < keys.size(); i++) {
                if (i > 0) {
                    b.append(',');
                }
                string(b, keys.get(i));
                b.append(':');
                write(b, m.get(keys.get(i)));
            }
            b.append('}');
        } else {
            throw new IllegalArgumentException("non-integer number or unsupported value: " + v);
        }
    }

    private static void string(StringBuilder b, String s) {
        b.append('"');
        for (int i = 0; i < s.length(); i++) {
            char c = s.charAt(i);
            switch (c) {
                case '"' -> b.append("\\\"");
                case '\\' -> b.append("\\\\");
                case '\b' -> b.append("\\b");
                case '\f' -> b.append("\\f");
                case '\n' -> b.append("\\n");
                case '\r' -> b.append("\\r");
                case '\t' -> b.append("\\t");
                default -> {
                    if (c < 0x20) {
                        b.append(String.format("\\u%04x", (int) c));
                    } else {
                        b.append(c);
                    }
                }
            }
        }
        b.append('"');
    }
}
