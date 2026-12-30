package activitytest

import genactivity "github.com/halvo/halvo/gen/activity"

// OperationEvents maps every recorded write operation of
// contracts/openapi/panel.yaml to the catalog events it may record
// (SPEC-0008 D56, D59: the closed write set; cross-review M2). Together
// with genactivity.NotRecorded() it must cover exactly the write
// operations of the contract, which internal/panel/activity/coverage_test.go
// reads from the contract itself; the permission matrix
// (internal/panel/httpapi) runs every operation and fails when one records
// an event outside its entry, or a not_recorded operation records any.
// SPEC-0009 and SPEC-0010 operations carry their final entry from their
// contract task on (SPEC-0009 D75, TASK-0080 and TASK-0090) while they are
// still 501 stubs; the matrix lists them as no-ops until their owner
// removes the stub.
var OperationEvents = map[string][]genactivity.Name{
	"applyEggUpdates":                {genactivity.AdminEggUpdate},
	"createNodeDiagnostics":          {genactivity.AdminNodeDiagnosticsCreate},
	"disableTelemetry":               {genactivity.AdminSettingsUpdate, genactivity.AdminIntegrationDisable},
	"enableTelemetry":                {genactivity.AdminSettingsUpdate, genactivity.AdminIntegrationEnable},
	"startNodeImagePrune":            {genactivity.AdminNodeImagePrune},
	"updateNodeDaemonSettings":       {genactivity.AdminNodeDaemonSettingsUpdate},
	"updateNodeIdentity":             {genactivity.AdminNodeUpdate},
	"uploadNodeDiagnostics":          {genactivity.AdminNodeDiagnosticsUpload},
	"uploadPanelLog":                 {genactivity.AdminLogsUpload},
	"deleteEggIcon":                  {genactivity.AdminEggIconDelete},
	"deleteServerIcon":               {genactivity.ServerSettingsIconDelete},
	"duplicateEgg":                   {genactivity.AdminEggDuplicate},
	"fetchEggIcon":                   {genactivity.AdminEggIconUpdate},
	"fetchServerIcon":                {genactivity.ServerSettingsIconUpdate},
	"uploadEggIcon":                  {genactivity.AdminEggIconUpdate},
	"uploadServerIcon":               {genactivity.ServerSettingsIconUpdate},
	"bulkUpdateNodeAllocationIP":     {genactivity.AdminAllocationIpChange},
	"deleteAccountAvatar":            {genactivity.AccountAvatarDelete},
	"deleteAdminUserAvatar":          {genactivity.AdminUserAvatarDelete},
	"uploadAccountAvatar":            {genactivity.AccountAvatarUpdate},
	"deleteAdminUserApiKey":          {genactivity.AdminUserApiKeyDelete},
	"deleteAdminUserSshKey":          {genactivity.AdminUserSshKeyDelete},
	"deleteAllServerBackups":         {genactivity.ServerBackupDelete},
	"importSchedule":                 {genactivity.ServerScheduleCreate},
	"sendAdminUserPasswordReset":     {genactivity.AdminUserPasswordResetSend},
	"sendNodePowerAction":            {genactivity.AdminNodePower, genactivity.ServerPowerKill, genactivity.ServerPowerRestart, genactivity.ServerPowerStart, genactivity.ServerPowerStop},
	"setAdminUserServersSuspension":  {genactivity.AdminUserServersSuspension, genactivity.AdminServerSuspend, genactivity.AdminServerUnsuspend},
	"unlinkAdminUserIdentity":        {genactivity.AdminUserIdentityUnlink},
	"updateAdminUserPreferences":     {genactivity.AdminUserPreferencesUpdate},
	"bulkDeleteNodeAllocations":      {genactivity.AdminAllocationDelete},
	"changePassword":                 {genactivity.AccountPasswordChange},
	"cleanupOrphanedDatabase":        {genactivity.AdminDatabaseCleanup},
	"confirmEggImport":               {genactivity.AdminEggCreate, genactivity.AdminEggUpdate},
	"confirmEmailChange":             {genactivity.AccountEmailChange},
	"confirmPasswordReset":           {genactivity.AccountPasswordReset},
	"confirmSetupEmail":              {genactivity.AccountMfaEnable},
	"confirmSetupTotp":               {genactivity.AccountMfaEnable},
	"confirmTotpSetup":               {genactivity.AccountMfaEnable},
	"createAccountApiKey":            {genactivity.AccountApiKeyCreate},
	"createAdminDatabase":            {genactivity.ServerDatabaseCreate},
	"createAdminUser":                {genactivity.AdminUserCreate, genactivity.AdminUserRoleAssign},
	"createAdminWebhook":             {genactivity.AdminWebhookCreate},
	"createApplicationApiKey":        {genactivity.AdminApiKeyCreate},
	"createBackup":                   {genactivity.ServerBackupStart},
	"createBackupDownload":           {genactivity.ServerBackupDownload},
	"createBackupTarget":             {genactivity.AdminBackupTargetCreate},
	"createDatabase":                 {genactivity.ServerDatabaseCreate},
	"createDatabaseHost":             {genactivity.AdminDatabaseHostCreate},
	"createEgg":                      {genactivity.AdminEggCreate},
	"createEggImport":                {genactivity.AdminEggImport},
	"createIdentityProvider":         {genactivity.AdminIdentityProviderCreate},
	"createNode":                     {genactivity.AdminNodeCreate},
	"createNodeAllocations":          {genactivity.AdminAllocationCreate},
	"createRole":                     {genactivity.AdminRoleCreate},
	"createSchedule":                 {genactivity.ServerScheduleCreate},
	"createScheduleTask":             {genactivity.ServerTaskCreate},
	"createServer":                   {genactivity.AdminServerCreate},
	"createServerAllocation":         {genactivity.ServerAllocationCreate},
	"createServerWebhook":            {genactivity.ServerWebhookCreate},
	"createSshKey":                   {genactivity.AccountSshKeyCreate},
	"createSubuser":                  {genactivity.ServerSubuserCreate},
	"decommissionNode":               {genactivity.AdminNodeDecommission},
	"deleteAccount":                  {genactivity.AccountDelete},
	"deleteAccountApiKey":            {genactivity.AccountApiKeyDelete},
	"deleteAccountSession":           {genactivity.AccountSessionRevoke},
	"deleteAdminBackup":              {genactivity.AdminBackupDelete},
	"deleteAdminDatabase":            {genactivity.ServerDatabaseDelete},
	"deleteAdminUser":                {genactivity.AdminUserDelete},
	"deleteAdminWebhook":             {genactivity.AdminWebhookDelete},
	"deleteApplicationApiKey":        {genactivity.AdminApiKeyDelete},
	"deleteBackup":                   {genactivity.ServerBackupDelete},
	"deleteBackupTarget":             {genactivity.AdminBackupTargetDelete},
	"deleteBrandingAsset":            {genactivity.AdminSettingsUpdate},
	"deleteDatabase":                 {genactivity.ServerDatabaseDelete},
	"deleteDatabaseHost":             {genactivity.AdminDatabaseHostDelete},
	"deleteEgg":                      {genactivity.AdminEggDelete},
	"deleteIdentityProvider":         {genactivity.AdminIdentityProviderDelete},
	"deleteNode":                     {genactivity.AdminNodeDelete},
	"deleteNodeAllocation":           {genactivity.AdminAllocationDelete},
	"deletePanelLog":                 {genactivity.AdminLogsDelete},
	"deletePasskey":                  {genactivity.AccountPasskeyRemove},
	"deleteRole":                     {genactivity.AdminRoleDelete},
	"deleteSchedule":                 {genactivity.ServerScheduleDelete},
	"deleteScheduleTask":             {genactivity.ServerTaskDelete},
	"deleteServer":                   {genactivity.AdminServerDelete},
	"deleteServerAllocation":         {genactivity.ServerAllocationDelete},
	"deleteServerWebhook":            {genactivity.ServerWebhookDelete},
	"deleteSshKey":                   {genactivity.AccountSshKeyDelete},
	"deleteSubuser":                  {genactivity.ServerSubuserDelete},
	"disableEmailMfa":                {genactivity.AccountMfaDisable},
	"disableTotp":                    {genactivity.AccountMfaDisable},
	"enableEmailMfa":                 {genactivity.AccountMfaEnable},
	"enterSudo":                      {genactivity.AuthSudo, genactivity.AuthRecoveryCodeUse, genactivity.AccountPasskeySuspect},
	"executeSchedule":                {genactivity.ServerScheduleExecute},
	"finishPasskeyLogin":             {genactivity.AuthLogin, genactivity.AuthLoginFailed, genactivity.AccountPasskeySuspect},
	"finishSetupPasskey":             {genactivity.AccountPasskeyAdd},
	"forceFailBackup":                {genactivity.AdminBackupForceFail, genactivity.ServerBackupFail},
	"forgetOrphanedDatabase":         {genactivity.AdminDatabaseForget},
	"login":                          {genactivity.AuthLogin},
	"logout":                         {genactivity.AuthLogout},
	"moveBackupRepository":           {genactivity.AdminBackupRepositoryMove},
	"powerServer":                    {genactivity.ServerPowerKill, genactivity.ServerPowerRestart, genactivity.ServerPowerStart, genactivity.ServerPowerStop},
	"redeemRecoveryTicket":           {genactivity.AuthRecoveryRedeem},
	"redeliverAdminWebhookDelivery":  {genactivity.AdminWebhookRedeliver},
	"redeliverServerWebhookDelivery": {genactivity.ServerWebhookRedeliver},
	"refreshAdminHealth":             {genactivity.AdminHealthRefresh},
	"refreshEgg":                     {genactivity.AdminEggRefresh},
	"regenerateRecoveryCodes":        {genactivity.AccountRecoveryCodesRegenerate},
	"registerPasskey":                {genactivity.AccountPasskeyAdd},
	"reinstallClientServer":          {genactivity.ServerReinstall},
	"reinstallServer":                {genactivity.ServerReinstall},
	"renamePasskey":                  {genactivity.AccountPasskeyRename},
	"requestEmailChange":             {genactivity.AccountEmailChangeRequest},
	"requestPasswordReset":           {genactivity.AccountPasswordResetRequest},
	"resendAdminAccountSetup":        {genactivity.AdminUserSetupResend},
	"resetAdminUserMfa":              {genactivity.AdminUserMfaReset},
	"restoreAdminBackup":             {genactivity.ServerBackupRestore},
	"restoreBackup":                  {genactivity.ServerBackupRestore},
	// SPEC-0015 D39 (TASK-0450 contract, W2 implements): the pre-backup
	// start, the restore when it starts, and the restore failure when the
	// pre-backup fails.
	"restoreBackupWithSafetyBackup":    {genactivity.ServerBackupStart, genactivity.ServerBackupRestore, genactivity.ServerBackupRestoreFail},
	"reviewSuspiciousBackup":           {genactivity.AdminBackupReviewSuspicious},
	"revokeOtherSessions":              {genactivity.AccountSessionRevoke},
	"rotateAdminDatabasePassword":      {genactivity.ServerDatabaseRotatePassword},
	"rotateAdminWebhookSecret":         {genactivity.AdminWebhookRotateSecret},
	"rotateBackupRepositoryCredential": {genactivity.AdminBackupTargetRotateCredential},
	"rotateDatabasePassword":           {genactivity.ServerDatabaseRotatePassword},
	"rotateHealthToken":                {genactivity.AdminHealthTokenRotate},
	"rotateServerWebhookSecret":        {genactivity.ServerWebhookRotateSecret},
	"sendServerCommand":                {genactivity.ServerConsoleCommand},
	"setAdminUserRoot":                 {genactivity.AdminUserRootGrant, genactivity.AdminUserRootRevoke},
	"setNodeBackupTarget":              {genactivity.AdminNodeBackupTarget},
	"setPrimaryServerAllocation":       {genactivity.ServerAllocationPrimary},
	"setServerInstallState":            {genactivity.AdminServerInstallState},
	"setServerSuspension":              {genactivity.AdminServerSuspend, genactivity.AdminServerUnsuspend},
	"setupAccount":                     {genactivity.AccountSetup},
	"unlinkIdentity":                   {genactivity.AccountIdentityUnlink},
	"updateAccount":                    {genactivity.AccountProfileUpdate, genactivity.AccountUsernameChange},
	"updateAccountSftp":                {genactivity.AccountSftpUpdate},
	"updateAdminBackup":                {genactivity.AdminBackupUnlock, genactivity.AdminBackupUpdate},
	"updateAdminServerStartup":         {genactivity.AdminServerStartup},
	"updateAdminUser":                  {genactivity.AdminUserUpdate, genactivity.AdminUserPasswordSet, genactivity.AdminUserSuspend, genactivity.AdminUserUnsuspend, genactivity.AdminUserRoleAssign, genactivity.AdminUserRoleRemove},
	"updateAdminWebhook":               {genactivity.AdminWebhookUpdate},
	"updateBackup":                     {genactivity.ServerBackupLock, genactivity.ServerBackupRename, genactivity.ServerBackupUnlock},
	"updateBackupTarget":               {genactivity.AdminBackupTargetUpdate},
	"updateDatabaseHost":               {genactivity.AdminDatabaseHostUpdate},
	"updateEgg":                        {genactivity.AdminEggUpdate},
	"updateIdentityProvider":           {genactivity.AdminIdentityProviderUpdate},
	"updateNodeAllocation":             {genactivity.AdminAllocationUpdate},
	"updateNodeSettings":               {genactivity.AdminNodeUpdate},
	"updateRole":                       {genactivity.AdminRoleUpdate},
	"updateSchedule":                   {genactivity.ServerScheduleUpdate},
	"updateScheduleTask":               {genactivity.ServerTaskUpdate},
	"updateServerAllocation":           {genactivity.ServerAllocationUpdate},
	"updateServerAllocations":          {genactivity.AdminServerAllocations},
	"updateServerDetails":              {genactivity.AdminServerDetails},
	"updateServerDescription":          {genactivity.ServerSettingsDescription},
	"updateServerFeatureLimits":        {genactivity.AdminServerFeatureLimits},
	"updateServerResources":            {genactivity.AdminServerResources},
	"updateServerSettings":             {genactivity.ServerSettingsDescription, genactivity.ServerSettingsRename},
	"updateServerStartup":              {genactivity.ServerStartupEdit, genactivity.ServerStartupImage},
	"updateServerWebhook":              {genactivity.ServerWebhookUpdate},
	"updateSettings":                   {genactivity.AdminSettingsUpdate, genactivity.AdminIntegrationEnable, genactivity.AdminIntegrationDisable},
	"updateSubuser":                    {genactivity.ServerSubuserUpdate},
	"uploadBrandingAsset":              {genactivity.AdminSettingsUpdate},
	"verifyMfaEmailCode":               {genactivity.AuthMfaSuccess, genactivity.AuthMfaFailure, genactivity.AuthLogin},
	"verifyMfaPasskey":                 {genactivity.AuthMfaSuccess, genactivity.AuthMfaFailure, genactivity.AccountPasskeySuspect, genactivity.AuthLogin},
	"verifyMfaRecoveryCode":            {genactivity.AuthMfaSuccess, genactivity.AuthMfaFailure, genactivity.AuthRecoveryCodeUse, genactivity.AuthLogin},
	"verifyMfaTotp":                    {genactivity.AuthMfaSuccess, genactivity.AuthMfaFailure, genactivity.AuthLogin},
	"verifySudoEmailCode":              {genactivity.AuthSudo},

	// SPEC-0011 (TASK-0103, D42): the final entries of the transfer
	// (TASK-0105) and mount (TASK-0106) write operations.
	"cancelServerTransfer": {genactivity.AdminServerTransferCancel},
	"cancelTransferBatch":  {genactivity.AdminServerTransferCancel},
	"createMount":          {genactivity.AdminMountCreate},
	"createTransferBatch":  {genactivity.AdminServerTransferStart},
	"deleteMount":          {genactivity.AdminMountDelete},
	"revertServerTransfer": {genactivity.AdminServerTransferRevert},
	"setServerMount":       {genactivity.ServerMountToggle},
	"setServerMounts":      {genactivity.AdminServerMounts},
	"startServerTransfer":  {genactivity.AdminServerTransferStart},
	"updateMount":          {genactivity.AdminMountUpdate},

	// SPEC-0012 (TASK-0111, D47(5)): the final entries of the update
	// (TASK-0114), setup and egg index (TASK-0116) write operations, still
	// 501 stubs; the egg index import reuses the egg import event.
	"completeSetup":        {genactivity.AdminSetupComplete},
	"createEggIndexSource": {genactivity.AdminEggIndexSourceAdd},
	"deleteEggIndexSource": {genactivity.AdminEggIndexSourceDelete},
	"importIndexEgg":       {genactivity.AdminEggImport},
	"startNodeUpdates":     {genactivity.AdminUpdateNodeStart},
	"startPanelUpdate":     {genactivity.AdminUpdateStart},

	// SPEC-0013 (TASK-0120, D30(1)): the admin banners record the settings
	// event like SPEC-0010 D50 branding (TASK-0123, still a 501 stub); the
	// macvlan pool (updateNodeSettings) and network_mode
	// (updateAdminServerStartup) keep their existing entries.
	"updateAdminBanners": {genactivity.AdminSettingsUpdate},
}

// DaemonOperationEvents maps every recorded write operation of
// contracts/openapi/daemon.yaml (the File API on the data path) to the
// daemon events it records (SPEC-0008 D60, D66: the closed write set
// includes daemon.yaml). Together with genactivity.NotRecorded() it covers
// exactly the daemon's write operations (TestWriteOperationCoverage); the
// daemon asserts the events in its own tests (TASK-0073), because the
// panel matrix never runs these operations.
var DaemonOperationEvents = map[string][]genactivity.Name{
	"changeMode":      {genactivity.ServerFileChmod},
	"createArchive":   {genactivity.ServerFileCompress},
	"createDirectory": {genactivity.ServerFileCreateDirectory},
	"deleteEntries":   {genactivity.ServerFileDelete},
	"downloadFile":    {genactivity.ServerFileDownload},
	"extractArchive":  {genactivity.ServerFileDecompress},
	"moveEntries":     {genactivity.ServerFileRename},
	"writeContent":    {genactivity.ServerFileWrite},
	"linkUploadFiles": {genactivity.ServerFileWrite}, // TASK-0615

	// SPEC-0014 (TASK-0128, D64): the final entries of the copy, pull and
	// archive download (TASK-0133, still 501 stubs); the archive download
	// reuses server:file.download with file_count and paths. The
	// download-session exchange is not_recorded (its session records
	// server:file.download at the first byte).
	"copyFile":        {genactivity.ServerFileCopy},
	"createPull":      {genactivity.ServerFilePull},
	"downloadArchive": {genactivity.ServerFileDownload},
}

// ReadOperationEvents maps the read (GET) operations that record an event
// to it (TASK-0148 FT-P1: the account export records account:data.export).
// The list is closed like OperationEvents: TestWriteOperationCoverage
// checks that each entry is a GET operation of panel.yaml, and the
// permission matrix accepts these events only for these operations.
var ReadOperationEvents = map[string][]genactivity.Name{
	"downloadNodeDiagnostics": {genactivity.AdminNodeDiagnosticsDownload},
	"listAdminUserApiKeys":    {genactivity.AdminUserApiKeysRead},
	"listAdminUserSshKeys":    {genactivity.AdminUserSshKeysRead},
	"exportAccount":           {genactivity.AccountDataExport},
	"getDatabasePassword":     {genactivity.ServerDatabaseViewPassword},
}
