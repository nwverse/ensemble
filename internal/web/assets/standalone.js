// Only the standalone document loads this HTTP transport. Persona uses its guest.
const standalone = {
  meta: () => fetch('/v1/web/meta'),
  events: (space, headers, signal) => fetch(`/v1/spaces/${encodeURIComponent(space)}/events`, {headers, signal}),
  rpc: (space, headers, method, params) => fetch(`/v1/spaces/${encodeURIComponent(space)}/rpc`, {
    method: 'POST', headers, body: JSON.stringify({method, params: params || {}})
  }),
  tile(provider, lang) {
    const suffix = (provider === 'echo' || provider === 'muse2api') && lang === 'zh' ? '.zh' : '';
    return `/v1/tiles/${encodeURIComponent(provider)}${suffix}.png`;
  },
  isTile: img => img.src.includes('/v1/tiles/')
};
