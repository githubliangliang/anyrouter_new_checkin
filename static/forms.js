const accountDialog = document.querySelector('#account-dialog');
const accountForm = accountDialog.querySelector('form');
const accountFields = accountForm.elements;

function updateAccountFields() {
  const { site, mode, email, api_user, secret } = accountFields;
  const editing = accountForm.dataset.editing === 'true';
  const selected = site.selectedOptions[0]?.dataset;
  const showMode = selected?.profile === 'anyrouter' ||
    (editing && selected?.profile === 'token' && ['password', 'cookie'].includes(accountForm.dataset.mode));
  const keepLegacyCookie = editing && accountForm.dataset.mode === 'cookie';
  const cookieOption = mode.querySelector('option[value="cookie"]');
  if (cookieOption) {
    cookieOption.hidden = !keepLegacyCookie;
    cookieOption.disabled = !keepLegacyCookie;
  }
  if (!keepLegacyCookie && mode.value === 'cookie') {
    mode.value = 'password';
  }
  const cookie = showMode && mode.value === 'cookie';
  const password = (showMode && mode.value === 'password') || selected?.profile === 'agentrouter';

  accountForm.querySelector('[data-mode-field]').hidden = !showMode;
  accountForm.querySelector('[data-email-field]').hidden = !password;
  accountForm.querySelector('[data-user-field]').hidden = password;
  site.disabled = editing;
  mode.disabled = editing || !showMode;
  email.disabled = !password;
  email.required = password;
  api_user.disabled = password;
  api_user.required = cookie || selected?.requireApiUser === 'true';
  secret.required = !editing;

  email.type = selected?.profile === 'anyrouter' ? 'text' : 'email';
  accountForm.querySelector('[data-login-label]').textContent = selected?.profile === 'anyrouter' ? '用户名或邮箱' : '邮箱';
  accountForm.querySelector('[data-secret-label]').textContent = password ? '密码' : cookie ? 'Session Cookie' : '访问令牌';
  const hint = accountForm.querySelector('#account-hint');
  if (editing) {
    hint.textContent = '留空保留现有凭据。';
  } else if (cookie) {
    hint.textContent = selected?.profile === 'anyrouter'
      ? '仅适用于仍支持 session Cookie 的旧版站点；New API v1.0（如 AnyRouter）请改用访问令牌或密码登录。'
      : '可以粘贴 session 的值或完整 Cookie 请求头。';
  } else if (!password && selected?.profile === 'anyrouter') {
    hint.textContent = '在站点「安全设置」创建访问令牌，至少勾选 wallet:write（勾选 wallet:read 和 profile:read 可同步查询额度）。';
  } else {
    hint.textContent = '';
  }
  hint.hidden = hint.textContent === '';
}

for (const select of [accountFields.site, accountFields.mode]) {
  select.addEventListener('change', () => {
    accountFields.secret.value = '';
    updateAccountFields();
  });
}

for (const button of document.querySelectorAll('[data-edit-account]')) {
  button.addEventListener('click', () => {
    const { editAccount, accountName, site, mode, email, apiUser, useProxy } = button.dataset;
    const editing = Boolean(editAccount);
    accountForm.action = editAccount || '/accounts';
    accountForm.dataset.editing = String(editing);
    accountForm.dataset.mode = mode || '';
    accountFields.name.value = accountName || '';
    accountFields.site.value = site || accountFields.site.options[0]?.value || '';
    accountFields.mode.value = mode || 'password';
    accountFields.email.value = email || '';
    accountFields.api_user.value = apiUser || '';
    accountFields.use_proxy.checked = useProxy === 'true';
    accountFields.secret.value = '';
    accountDialog.querySelector('h2').textContent = editing ? '编辑账号' : '添加账号';
    accountForm.querySelector('[data-submit-account]').textContent = editing ? '保存修改' : '添加账号';
    accountForm.querySelector('[data-account-error]')?.remove();
    updateAccountFields();
    accountDialog.showModal();
  });
}

const deleteDialog = document.querySelector('#delete-dialog');
for (const button of document.querySelectorAll('[data-delete-account]')) {
  button.addEventListener('click', () => {
    deleteDialog.querySelector('[data-delete-name]').textContent = button.dataset.accountName;
    deleteDialog.querySelector('form').action = button.dataset.deleteAccount;
    deleteDialog.showModal();
  });
}

for (const button of document.querySelectorAll('[data-close-dialog]')) {
  button.addEventListener('click', () => button.closest('dialog').close());
}
accountDialog.addEventListener('close', () => { accountFields.secret.value = ''; });
updateAccountFields();
if (accountDialog.hasAttribute('data-reopen')) {
  accountDialog.showModal();
}

for (const form of document.querySelectorAll('[data-checkin]')) {
  const button = form.querySelector('button');
  form.addEventListener('submit', () => {
    button.disabled = true;
    button.textContent = '签到中…';
  });
  window.addEventListener('pageshow', () => {
    button.disabled = false;
    button.textContent = '签到';
  });
}

const batchForm = document.querySelector('#batch-checkin');
if (batchForm) {
  const accounts = [...document.querySelectorAll('input[name="account_id"][form="batch-checkin"]')];
  const selectAll = batchForm.querySelector('[data-select-all]');
  const selectedCount = batchForm.querySelector('[data-selected-count]');
  const submit = batchForm.querySelector('button[type="submit"]');
  let submitting = false;

  function updateBatchSelection() {
    const count = accounts.filter(account => account.checked).length;
    selectAll.checked = count === accounts.length;
    selectAll.indeterminate = count > 0 && !selectAll.checked;
    selectedCount.textContent = `已选 ${count} 个`;
    submit.disabled = submitting || count === 0;
  }

  selectAll.addEventListener('change', () => {
    for (const account of accounts) account.checked = selectAll.checked;
    updateBatchSelection();
  });
  for (const account of accounts) account.addEventListener('change', updateBatchSelection);
  batchForm.addEventListener('submit', event => {
    if (submit.disabled) {
      event.preventDefault();
      return;
    }
    submitting = true;
    submit.disabled = true;
    submit.textContent = '批量签到中…';
  });
  window.addEventListener('pageshow', () => {
    submitting = false;
    submit.textContent = '批量签到';
    updateBatchSelection();
  });
  updateBatchSelection();
}
