-- 004_enable_rls.sql: Lock down Supabase Data API (anon/authenticated) by enabling RLS on all public tables.
-- The Go backend connects as the postgres role (which bypasses RLS), so backend operations remain unaffected.

DO $$
DECLARE
    tbl RECORD;
BEGIN
    FOR tbl IN
        SELECT tablename
        FROM pg_tables
        WHERE schemaname = 'public'
    LOOP
        EXECUTE format('ALTER TABLE public.%I ENABLE ROW LEVEL SECURITY;', tbl.tablename);
    END LOOP;
END $$;
