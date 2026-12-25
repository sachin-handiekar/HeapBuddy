import java.util.ArrayList;
import java.util.Arrays;
import java.util.List;

/** Loaded by its own class loader, like an application in a server. */
public class ReportsPlugin {
    static final List<int[]> TEMPLATES = new ArrayList<>();

    static {
        for (int i = 0; i < 100; i++) {
            int[] template = new int[500];
            Arrays.setAll(template, k -> k);
            TEMPLATES.add(template);
        }
    }
}
