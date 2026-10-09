-- Runs once on a fresh volume, after 00_roles.sql. Migrations then run as sooquna_owner.
CREATE DATABASE sooquna OWNER sooquna_owner;
\connect sooquna
ALTER SCHEMA public OWNER TO sooquna_owner;
