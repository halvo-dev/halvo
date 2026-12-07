package dev.halvo.bench;

import com.destroystokyo.paper.event.server.ServerTickEndEvent;
import java.io.BufferedWriter;
import java.io.IOException;
import java.lang.management.ManagementFactory;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.nio.file.Path;
import java.util.Locale;
import me.lucko.spark.api.Spark;
import me.lucko.spark.api.statistic.StatisticWindow;
import org.bukkit.Bukkit;
import org.bukkit.event.EventHandler;
import org.bukkit.event.Listener;
import org.bukkit.event.server.ServerCommandEvent;
import org.bukkit.event.player.PlayerJoinEvent;
import org.bukkit.Location;
import org.bukkit.Material;
import org.bukkit.plugin.java.JavaPlugin;

/** Original Halvo code. The probe's JSONL protocol is independent of upstream code. */
public final class HalvoBenchProbe extends JavaPlugin implements Listener {
    private BufferedWriter output;
    private String phase = "idle";
    private long started;
    private long sparkAt;
    private boolean failed;
    private int plannedBots;

    @Override public void onEnable() {
        try {
            Path dir = getDataFolder().toPath();
            Files.createDirectories(dir);
            output = Files.newBufferedWriter(dir.resolve("probe.jsonl"), StandardCharsets.UTF_8);
            plannedBots = getConfig().getInt("bots");
            if (plannedBots < 1 || plannedBots > 40) throw new IllegalStateException("Invalid planned bot count");
            Bukkit.getPluginManager().registerEvents(this, this);
            Bukkit.getMessenger().registerOutgoingPluginChannel(this, "halvobench:keepalive");
            Bukkit.getMessenger().registerIncomingPluginChannel(this, "halvobench:keepalive", (channel, player, data) -> {
                if (data.length == 4 && player.getName().matches("hb[0-9]{3}")) {
                    player.sendPluginMessage(this, channel, data);
                }
            });
        } catch (IOException e) { throw new IllegalStateException("Cannot open benchmark output", e); }
    }

    @EventHandler public void command(ServerCommandEvent event) {
        String command = event.getCommand();
        if (!command.startsWith("halvobench ")) return;
        event.setCancelled(true);
        String next = command.substring(11);
        if (!next.equals("pregen") && !next.equals("bots") && !next.equals("idle")) return;
        phase = next;
        started = System.nanoTime();
        sparkAt = started + 60_000_000_000L;
        write(String.format(Locale.ROOT, "{\"version\":1,\"kind\":\"phase\",\"phase\":\"%s\",\"ms\":%d}", phase, ManagementFactory.getRuntimeMXBean().getUptime()));
        try { output.flush(); } catch (IOException e) { fail(); }
    }

    @EventHandler public void join(PlayerJoinEvent event) {
        var player = event.getPlayer();
        if (!player.getName().matches("hb[0-9]{3}")) return;
        var world = player.getWorld();
        // One deterministic walking pad, identical for every fresh world/variant.
        // The rest of the pre-generation area uses ordinary seeded terrain.
        for (int x = -32; x <= 82; x++) for (int z = -32; z <= 32; z++) {
            world.getBlockAt(x, 99, z).setType(Material.STONE, false);
            world.getBlockAt(x, 100, z).setType(Material.AIR, false);
            world.getBlockAt(x, 101, z).setType(Material.AIR, false);
        }
        int index = Integer.parseInt(player.getName().substring(2));
        player.teleport(new Location(world,
            getConfig().getDouble("spawn.x") + index * getConfig().getDouble("spawn.spacing"),
            getConfig().getDouble("spawn.y"), getConfig().getDouble("spawn.z")));
    }

    @EventHandler public void tick(ServerTickEndEvent event) {
        if (failed || phase.equals("idle")) return;
        long now = System.nanoTime();
        long elapsed = (now - started) / 1_000_000L;
        long connected = Bukkit.getOnlinePlayers().stream().filter(p -> p.getName().matches("hb[0-9]{3}") && Integer.parseInt(p.getName().substring(2)) < plannedBots).count();
        write(String.format(Locale.ROOT, "{\"version\":1,\"kind\":\"tick\",\"phase\":\"%s\",\"tick\":%d,\"elapsed_ms\":%d,\"ms\":%.9f,\"connected\":%d}", phase, event.getTickNumber(), elapsed, event.getTickDuration(), connected));
        if (phase.equals("bots") && now >= sparkAt) {
            try {
                // Paper also ships spark API classes. Resolve the enabled
                // Bukkit plugin's public service instead of its static holder.
                Spark spark = Bukkit.getServicesManager().load(Spark.class);
                if (spark == null) {
                    getLogger().severe("The pinned spark Bukkit service is unavailable");
                    fail();
                    return;
                }
                var statistics = spark.mspt();
                if (statistics == null) {
                    getLogger().severe("The pinned spark API does not expose MSPT statistics");
                    fail();
                    return;
                }
                var window = statistics.poll(StatisticWindow.MillisPerTick.MINUTES_1);
                write(String.format(Locale.ROOT, "{\"version\":2,\"kind\":\"spark\",\"phase\":\"bots\",\"elapsed_ms\":%d,\"p50_ms\":%.9f,\"p95_ms\":%.9f,\"p99_ms\":null,\"max_ms\":%.9f}", elapsed, window.median(), window.percentile95th(), window.max()));
                sparkAt += 60_000_000_000L;
                output.flush();
            } catch (RuntimeException | IOException e) {
                getLogger().severe("Spark sample failed: " + e.getClass().getName());
                fail();
            }
        }
    }

    private void write(String line) {
        try { output.write(line); output.newLine(); } catch (IOException e) { fail(); }
    }
    private void fail() {
        failed = true;
        getLogger().severe("Benchmark probe failed; this run must be invalidated");
        try { output.write("{\"version\":1,\"kind\":\"error\"}\n"); output.flush(); } catch (IOException ignored) { /* Driver also rejects incomplete windows. */ }
    }
    @Override public void onDisable() {
        if (output != null) try { output.close(); } catch (IOException e) { getLogger().severe("Cannot close probe output"); }
    }
}
