// SPDX-License-Identifier: AGPL-3.0-or-later

// The clock in the bar shows the time in Berlin, the timezone the service
// keeps its times in (spec §4.2).
const clock = document.getElementById('clock');

if (clock) {
  const tick = () => {
    clock.textContent = new Intl.DateTimeFormat('de-DE', {
      timeZone: 'Europe/Berlin',
      hour: '2-digit',
      minute: '2-digit',
      hour12: false,
    }).format(new Date());
  };
  tick();
  setInterval(tick, 60000);
}
