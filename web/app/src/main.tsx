import { detectLocale, loadCatalog } from "@/lib/i18n";
import { initTheme } from "@/lib/theme";
import "./styles.css";

initTheme();
// TASK-0187, TASK-0437: start the detected catalog before loading React and
// the route tree. start() still activates it before rendering any UI.
const initialLocale = detectLocale();
void loadCatalog(initialLocale).catch(() => undefined);
void import("./routes/-app-entry").then(({ start }) => start(initialLocale));
