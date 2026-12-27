-- Everything the runtime and backup roles, their sign-in wrappers and PUBLIC can
-- reach. Shared by db-grant-check.sh and db-grant-inventory.sh so the check and
-- the record can never look at different things.
WITH roles(name) AS (VALUES ('kredit_app'),('kredit_worker'),('kredit_backup'),('kredit_app_login'),('kredit_worker_login'),('kredit_backup_login'),('PUBLIC')),
grants AS (
 -- Tables and views.
 SELECT coalesce(r.rolname,'PUBLIC') AS who, 'table' AS kind, n.nspname||'.'||c.relname AS object, lower(a.privilege_type) AS privilege
 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace CROSS JOIN LATERAL aclexplode(c.relacl) a LEFT JOIN pg_roles r ON r.oid=a.grantee
 WHERE n.nspname IN ('app','ledger','jobs','public') AND c.relkind IN ('r','v','m','p','f')
 UNION ALL
 -- Single columns, which a table listing does not show.
 SELECT coalesce(r.rolname,'PUBLIC'),'column',n.nspname||'.'||c.relname||'('||t.attname||')',lower(a.privilege_type)
 FROM pg_attribute t JOIN pg_class c ON c.oid=t.attrelid JOIN pg_namespace n ON n.oid=c.relnamespace CROSS JOIN LATERAL aclexplode(t.attacl) a LEFT JOIN pg_roles r ON r.oid=a.grantee
 WHERE n.nspname IN ('app','ledger','jobs','public')
 UNION ALL
 SELECT coalesce(r.rolname,'PUBLIC'),'sequence',n.nspname||'.'||c.relname,lower(a.privilege_type)
 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace CROSS JOIN LATERAL aclexplode(c.relacl) a LEFT JOIN pg_roles r ON r.oid=a.grantee
 WHERE n.nspname IN ('app','ledger','jobs','public') AND c.relkind='S'
 UNION ALL
 -- "definer" functions run with their owner's rights. A function with no
 -- recorded grants is open to everyone, which is PostgreSQL's default.
 SELECT coalesce(r.rolname,'PUBLIC'),CASE WHEN p.prosecdef THEN 'definer-function' ELSE 'function' END,
  n.nspname||'.'||p.proname||'('||replace(pg_get_function_identity_arguments(p.oid),' ','_')||')',lower(a.privilege_type)
 FROM pg_proc p JOIN pg_namespace n ON n.oid=p.pronamespace CROSS JOIN LATERAL aclexplode(coalesce(p.proacl,acldefault('f',p.proowner))) a LEFT JOIN pg_roles r ON r.oid=a.grantee
 WHERE n.nspname IN ('app','ledger','jobs','public') AND NOT EXISTS(SELECT 1 FROM pg_depend d WHERE d.objid=p.oid AND d.classid='pg_proc'::regclass AND d.deptype='e')
 UNION ALL
 SELECT coalesce(r.rolname,'PUBLIC'),'schema',n.nspname,lower(a.privilege_type)
 FROM pg_namespace n CROSS JOIN LATERAL aclexplode(coalesce(n.nspacl,acldefault('n',n.nspowner))) a LEFT JOIN pg_roles r ON r.oid=a.grantee
 WHERE n.nspname IN ('app','ledger','jobs','public')
 UNION ALL
 -- What tables, sequences and functions created later will be granted.
 SELECT coalesce(r.rolname,'PUBLIC'),'default-'||CASE d.defaclobjtype WHEN 'r' THEN 'table' WHEN 'S' THEN 'sequence' WHEN 'f' THEN 'function' WHEN 'T' THEN 'type' ELSE 'schema' END,coalesce(n.nspname,'(any)'),lower(a.privilege_type)
 FROM pg_default_acl d LEFT JOIN pg_namespace n ON n.oid=d.defaclnamespace CROSS JOIN LATERAL aclexplode(d.defaclacl) a LEFT JOIN pg_roles r ON r.oid=a.grantee
 UNION ALL
 -- Which roles a sign-in may act as.
 SELECT m.rolname,'member-of',g.rolname,concat_ws(',',CASE WHEN x.inherit_option THEN 'inherit' END,CASE WHEN x.set_option THEN 'set' END,CASE WHEN x.admin_option THEN 'admin' END)
 FROM pg_auth_members x JOIN pg_roles m ON m.oid=x.member JOIN pg_roles g ON g.oid=x.roleid
 UNION ALL
 SELECT rolname,'role','(attributes)',concat_ws(',',CASE WHEN rolcanlogin THEN 'login' END,CASE WHEN rolsuper THEN 'superuser' END,CASE WHEN rolcreatedb THEN 'createdb' END,CASE WHEN rolcreaterole THEN 'createrole' END,CASE WHEN rolreplication THEN 'replication' END,CASE WHEN rolbypassrls THEN 'bypassrls' END,'exists')
 FROM pg_roles
)
SELECT who,kind,object,string_agg(DISTINCT privilege,',' ORDER BY privilege)
FROM grants JOIN roles ON roles.name=who
-- Sign-in wrappers exist only where passwords were installed, so a database
-- without them is not a difference.
WHERE (:'include_logins'='true' OR who NOT LIKE '%\_login')
GROUP BY who,kind,object ORDER BY 1,2,3;
