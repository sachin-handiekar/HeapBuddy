import com.sun.management.HotSpotDiagnosticMXBean;
import java.lang.management.ManagementFactory;
import java.util.ArrayList;
import java.util.HashMap;
import java.util.List;
import java.util.Map;

/** Writes sample.hprof: a small heap with a static list that only grows. */
public class HeapDumpGenerator {
    static final List<byte[]> memory = new ArrayList<>();
    static final Map<Integer, String> names = new HashMap<>();

    public static void main(String[] args) throws Exception {
        for (int i = 0; i < 4000; i++) {
            if (i % 4 == 0) memory.add(new byte[1024]);
            names.put(i, "Item number " + i);
        }
        Thread worker = new Thread(HeapDumpGenerator::idle, "worker");
        worker.setDaemon(true);
        worker.start();
        while (worker.getState() != Thread.State.TIMED_WAITING) {
            Thread.sleep(10);
        }

        HotSpotDiagnosticMXBean diagnostics =
                ManagementFactory.getPlatformMXBean(HotSpotDiagnosticMXBean.class);
        String[] pending = {"first", "second", "third"};

        // The Go tests look for this call on line 30, directly in main.
        diagnostics.dumpHeap(args[0], true);
        System.out.println("Wrote " + args[0] + " with " + pending.length + " jobs pending");
    }

    private static void idle() {
        try {
            Thread.sleep(600_000);
        } catch (InterruptedException e) {
            Thread.currentThread().interrupt();
        }
    }
}
