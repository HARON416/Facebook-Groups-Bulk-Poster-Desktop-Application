<script lang="ts">
  let { id, username = $bindable(''), password = $bindable(''), clear = $bindable(false), passwordSaved = false, disabled = false }:
    { id: string; username?: string; password?: string; clear?: boolean; passwordSaved?: boolean; disabled?: boolean } = $props();
</script>

<fieldset {disabled}>
  <legend>Facebook login (optional)</legend>
  <p>Sign in automatically when needed. Complete 2FA or verification in Chrome.</p>
  <label for={`${id}-username`}>Username (email or phone)</label>
  <input id={`${id}-username`} name="postika-facebook-username" class="ui-input" autocomplete="username" spellcheck="false" bind:value={username} required={!clear && (Boolean(password) || passwordSaved)} disabled={clear} maxlength="320" />
  <label for={`${id}-password`}>Password</label>
  <input id={`${id}-password`} name="postika-facebook-password" class="ui-input" type="password" autocomplete="current-password" bind:value={password} required={!clear && Boolean(username.trim()) && !passwordSaved} disabled={clear} maxlength="1024" />
  {#if passwordSaved}<p>Leave blank to keep the saved password. Enter a new password if you change the username.</p><label class="remove-login"><input type="checkbox" bind:checked={clear} /><span>Remove saved login</span></label>{/if}
  <p>Saved login is encrypted on this device.</p>
</fieldset>

<style>
  fieldset { display: grid; gap: var(--ui-field-gap); margin: .8rem 0 0; padding: 1.4rem; border: 1px solid var(--border); border-radius: .7rem; min-width: 0; }
  legend, label { color: var(--text); font-weight: var(--ui-label-weight); }
  legend { padding: 0 .5rem; }
  input:not([type=checkbox]) { width: 100%; min-width: 0; }
  p { color: var(--text-secondary); line-height: 1.6; font-size: var(--ui-small-size); }
  .remove-login { display: flex; align-items: center; gap: .8rem; font-weight: 400; cursor: pointer; }
</style>
