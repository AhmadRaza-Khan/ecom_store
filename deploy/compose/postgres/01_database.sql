-- Runs once on a fresh volume, after 00_roles.sql. Migrations then run as ecom_owner.
CREATE DATABASE ecom OWNER ecom_owner;
\connect ecom
ALTER SCHEMA public OWNER TO ecom_owner;
