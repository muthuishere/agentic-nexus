# scheduler

## ADDED Requirements

### Requirement: Manifest schedules
Cron entries under `schedule:` in `agent.yaml` SHALL be synced into the durable
schedules partition at compile time (source = manifest); removing an entry from
the manifest SHALL remove its schedule row.

#### Scenario: Manifest schedule synced
- **WHEN** an agent declares a cron entry and is compiled
- **THEN** the schedules partition contains that entry with source manifest

### Requirement: Durable ticks without double-fire
The scheduler SHALL compute each schedule's next_run from its cron expression,
persist it, and on tick record a schedule_ticks row before running the agent
turn. After a restart the scheduler SHALL NOT re-fire a tick already recorded
for the same schedule and due time; ticks missed while the process was down
SHALL be skipped and logged, not replayed.

#### Scenario: Restart does not double-fire
- **WHEN** a tick fires, is recorded, and the scheduler restarts within the
  same period
- **THEN** the schedule runs exactly once for that due time

#### Scenario: Missed ticks skipped
- **WHEN** the process was down across two due times
- **THEN** on restart those ticks are skipped and next_run advances to the future

### Requirement: Agent-callable cron tool
Agents whose manifest sets `tools.cron: true` SHALL receive cron_create,
cron_list, and cron_delete tools operating on the same schedules partition
(source = tool), scoped to the calling agent.

#### Scenario: Agent creates its own schedule
- **WHEN** an agent calls cron_create with a valid cron and prompt
- **THEN** a schedule row exists with source tool and the agent's name

#### Scenario: Invalid cron rejected
- **WHEN** cron_create is called with an unparsable expression
- **THEN** the tool returns an error and no row is created
