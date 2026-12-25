import { cn } from "@/lib/utils";

/**
 * Where the panels of the main grid stand. In the document the servers follow
 * the usage, as on a phone; wide screens place the activity on the right:
 * beside the usage, or beside the servers for callers who may not read nodes.
 * `states`: the server states fill the column under a usage panel without a
 * curve.
 */
export function dashboardColumns({
  usage,
  activity,
  states,
}: {
  usage: boolean;
  activity: boolean;
  states: boolean;
}) {
  const below = usage && activity;
  return {
    grid: cn(
      "card-row grid min-w-0 grid-cols-1 gap-5 max-[780px]:gap-4",
      activity &&
        "min-[781px]:grid-cols-[minmax(0,1.55fr)_minmax(300px,1fr)] min-[781px]:[reading-flow:grid-rows] min-[1251px]:grid-cols-[minmax(0,1.8fr)_minmax(330px,1fr)]",
      states && "min-[781px]:grid-rows-[auto_1fr_auto]",
    ),
    servers: cn(
      below && "min-[781px]:col-span-full",
      below && (states ? "min-[781px]:row-start-3" : "min-[781px]:row-start-2"),
    ),
    activity: cn(
      "min-[781px]:col-start-2 min-[781px]:row-start-1",
      states && "min-[781px]:row-span-2",
    ),
    states: "min-[781px]:col-start-1 min-[781px]:row-start-2",
  };
}
