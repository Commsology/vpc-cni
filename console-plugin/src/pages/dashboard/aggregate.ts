import { HealthStatus, HealthState } from '../../health/types';
import { healthSeverity } from '../../health/topologyHealth';

export interface DashboardResource {
  id: string;
  kind: string;
  name: string;
  health: HealthStatus;
  href: string;
  topologyId?: string;
  area: string;
}

export interface FeedItem {
  id: string;
  kind: string;
  name: string;
  health: HealthStatus;
  href: string;
  topologyId?: string;
}

export interface AreaRollup {
  area: string;
  href: string;
  counts: Record<HealthState, number>;
  total: number;
}

export interface DashboardModel {
  feed: FeedItem[];
  rollups: AreaRollup[];
}

export interface AreaSpec {
  name: string;
  href: string;
}

const FEED_STATES: HealthState[] = ['attention', 'warning', 'working'];

function emptyCounts(): Record<HealthState, number> {
  return { ready: 0, working: 0, warning: 0, attention: 0, na: 0 };
}

// buildDashboardModel shapes an already-resolved resource list into the feed
// and per-area rollups. The feed holds attention/warning/working resources,
// most-severe first. `areas` fixes the rollup order and guarantees a tile even
// for zero-resource areas; each rollup's href is taken directly from the
// matching AreaSpec (the area's own list page), never derived from a
// resource's href.
export function buildDashboardModel(
  resources: DashboardResource[],
  areas: AreaSpec[],
): DashboardModel {
  const feed: FeedItem[] = resources
    .filter((res) => FEED_STATES.includes(res.health.state))
    .sort((a, b) => healthSeverity(b.health.state) - healthSeverity(a.health.state))
    .map(({ area: _area, ...item }) => item);

  const rollups: AreaRollup[] = areas.map(({ name, href }) => {
    const inArea = resources.filter((res) => res.area === name);
    const counts = emptyCounts();
    for (const res of inArea) counts[res.health.state] += 1;
    return {
      area: name,
      href,
      counts,
      total: inArea.length,
    };
  });

  return { feed, rollups };
}
