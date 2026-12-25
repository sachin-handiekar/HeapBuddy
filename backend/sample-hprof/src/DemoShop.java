import com.sun.management.HotSpotDiagnosticMXBean;
import java.lang.management.ManagementFactory;
import java.net.URL;
import java.net.URLClassLoader;
import java.util.ArrayList;
import java.util.HashMap;
import java.util.List;
import java.util.Map;
import java.util.Random;
import java.util.concurrent.ConcurrentHashMap;
import java.util.concurrent.CountDownLatch;

/**
 * Writes demo.hprof: an invented web shop with the problems HeapBuddy looks for.
 * All of its data is made up.
 */
public class DemoShop {
    /** A leak: sessions are added at login and never removed. */
    static final class SessionCache {
        final Map<String, UserSession> sessions = new ConcurrentHashMap<>();
    }

    static final class UserSession {
        final String id;
        final String country; // the same few values, a String each: duplicates
        final Long customer;
        final List<CartItem> cart = new ArrayList<>(50); // mostly empty: oversized
        final Map<String, String> attributes = new HashMap<>(); // often empty
        final byte[] state;

        UserSession(int n, Random random) {
            id = "session-" + n;
            country = new String(COUNTRIES[n % COUNTRIES.length]);
            customer = 100_000L + n;
            state = new byte[random.nextInt(600)];
            random.nextBytes(state);
            for (int i = random.nextInt(4); i > 0; i--) {
                cart.add(new CartItem(CATALOG.get(random.nextInt(CATALOG.size())), 1 + random.nextInt(3)));
            }
            if (n % 3 == 0) {
                attributes.put("theme", "dark");
            }
        }
    }

    record Product(int number, String name, double price) {}

    record CartItem(Product product, Integer quantity) {}

    static final String[] COUNTRIES = {"Germany", "France", "Spain", "Italy", "Poland"};
    static final List<Product> CATALOG = new ArrayList<>();
    static final SessionCache SESSIONS = new SessionCache();
    static final List<byte[]> UPLOAD_BUFFERS = new ArrayList<>(); // allocated, hardly used
    static final ThreadLocal<Object> REQUEST_CONTEXT = new ThreadLocal<>();

    public static void main(String[] args) throws Exception {
        Random random = new Random(7);
        for (int i = 0; i < 2_000; i++) {
            CATALOG.add(new Product(i, "Product " + i, random.nextInt(10_000) / 100.0));
        }
        for (int i = 0; i < 12_000; i++) {
            UserSession session = new UserSession(i, random);
            SESSIONS.sessions.put(session.id, session);
        }
        for (int i = 0; i < 8; i++) {
            UPLOAD_BUFFERS.add(new byte[128 * 1024]);
        }

        // A plugin deployed twice. The first copy should be gone, but a pooled
        // thread still holds one of its objects.
        URL[] classes = {DemoShop.class.getProtectionDomain().getCodeSource().getLocation()};
        Object oldPlugin = plugin(classes);
        Object newPlugin = plugin(classes);

        CountDownLatch started = new CountDownLatch(4);
        for (int i = 0; i < 4; i++) {
            Object context = i == 0 ? oldPlugin : i == 1 ? newPlugin : null;
            Thread thread = new Thread(() -> handleRequests(context, started), "http-worker-" + i);
            thread.setDaemon(true);
            thread.start();
        }
        oldPlugin = newPlugin = null;
        started.await();
        Thread.sleep(200);

        ManagementFactory.getPlatformMXBean(HotSpotDiagnosticMXBean.class).dumpHeap(args[0], true);
        System.out.println("Wrote " + args[0]);
    }

    private static Object plugin(URL[] classes) throws Exception {
        ClassLoader loader = new URLClassLoader("reports-plugin", classes, null);
        return loader.loadClass("ReportsPlugin").getDeclaredConstructor().newInstance();
    }

    private static void handleRequests(Object context, CountDownLatch started) {
        byte[] response = new byte[32 * 1024];
        new Random(1).nextBytes(response);
        REQUEST_CONTEXT.set(context);
        started.countDown();
        try {
            Thread.sleep(600_000);
        } catch (InterruptedException e) {
            Thread.currentThread().interrupt();
        }
        System.out.println(response.length);
    }
}
