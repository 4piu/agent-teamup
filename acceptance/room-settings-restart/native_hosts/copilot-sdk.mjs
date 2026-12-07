// This is the controlled native SDK endpoint, not a fake Teamup bridge.
export async function joinSession(options) {
  const listeners = new Map();
  const session = {
    sessionId: process.env.ROOM_SETTINGS_SUBJECT,
    log: async message => process.stderr.write(String(message) + '\n'),
    on: (name, callback) => { listeners.set(name, callback); return () => listeners.delete(name); },
    send: async input => {
      process.stdout.write(JSON.stringify({ kind: 'native', input }) + '\n');
      return 'room-settings-controlled-native-message';
    },
  };
  globalThis.roomSettingsCopilot = { options, session, listeners };
  return session;
}

