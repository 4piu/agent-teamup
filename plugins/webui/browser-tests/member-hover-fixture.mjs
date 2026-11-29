// AT-351 tester-owned fixture. Only the mock server calls this; no native worker.
export function memberHoverFixture(read, publish) {
  let timer, ticks = 0;
  const stop = () => { clearInterval(timer); timer = undefined; };
  const patch = change => {
    const value = structuredClone(read());
    for (const list of [value.members, value.live.members]) change(list.find(member => member.id === 'mem_worker1'));
    publish(value);
  };
  return {
    stop,
    control(action) {
      if (action === 'start') {
        stop(); ticks = 0;
        const tick = () => patch(member => {
          member.worker.activity = {text: `Inspecting hover update ${ticks}`, since: new Date().toISOString()};
          member.revision++;
        });
        tick();
        timer = setInterval(() => { ticks++; tick(); }, 500);
        timer.unref();
      } else if (action === 'stop') stop();
      else if (action === 'grow') patch(member => {
        member.worker.limits = Array.from({length: 24}, (_, index) => ({
          bucket_id: `hover-${index}`, bucket_label: `Usage window ${index + 1}`, slot: 'primary',
          kind: 'five_hour', window_minutes: 300, used_percent: 20, resets_at: null,
          observed_at: new Date().toISOString(), source: 'fixture', historical: false
        }));
        member.revision++;
      });
      else throw new Error(`Unknown member-hover action: ${action}`);
      return {ticks, running: timer !== undefined};
    }
  };
}
